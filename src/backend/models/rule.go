package models

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"magitrickle/utils/intID"

	"github.com/dlclark/regexp2"
)

// regexMatchTimeout bounds backtracking regex evaluation on DNS names so a
// pathological pattern cannot stall DNS handling.
const regexMatchTimeout = 10 * time.Millisecond

const (
	RuleTypeDomain    string = "domain"
	RuleTypeNamespace string = "namespace"
	RuleTypeWildcard  string = "wildcard"
	RuleTypeRegEx     string = "regex"
	RuleTypeSubnet    string = "subnet"
	RuleTypeSubnet6   string = "subnet6"
	RuleTypeDSCP      string = "dscp"
)

// dscpClassValues maps standard non-zero RFC 2474/2597/3246/5865/8622 DSCP class names to 6-bit values.
// CS0/BE (0) is intentionally excluded: matching DSCP 0 would capture all uncolored traffic.
var dscpClassValues = map[string]uint8{
	"le":   1,
	"cs1":  8,
	"af11": 10,
	"af12": 12,
	"af13": 14,
	"cs2":  16,
	"af21": 18,
	"af22": 20,
	"af23": 22,
	"cs3":  24,
	"af31": 26,
	"af32": 28,
	"af33": 30,
	"cs4":  32,
	"af41": 34,
	"af42": 36,
	"af43": 38,
	"cs5":  40,
	"va":   44,
	"ef":   46,
	"cs6":  48,
	"cs7":  56,
}

// ParseDSCP parses a non-zero DSCP value (decimal 1..63 or standard class name such as EF, AF31, CS1).
func ParseDSCP(raw string) (uint8, bool) {
	if raw == "" {
		return 0, false
	}
	if raw[0] >= '1' && raw[0] <= '9' {
		v, err := strconv.ParseUint(raw, 10, 8)
		if err != nil || v < 1 || v > 63 {
			return 0, false
		}
		return uint8(v), true
	}
	v, ok := dscpClassValues[strings.ToLower(raw)]
	return v, ok
}

type Rule struct {
	ID     intID.ID `yaml:"id"`
	Type   string   `yaml:"type"`
	Rule   string   `yaml:"rule"`
	Enable bool     `yaml:"enable"`

	compileOnce sync.Once
	compileErr  error
	compiled    func(string) bool
}

// WithID возвращает новое правило с теми же полями и другим ID. Правило не
// копируется по значению: в нём лежит состояние компиляции выражения.
func (d *Rule) WithID(id intID.ID) *Rule {
	return &Rule{ID: id, Type: d.Type, Rule: d.Rule, Enable: d.Enable}
}

func (d *Rule) Compile() error {
	d.compileOnce.Do(func() {
		switch d.Type {
		case RuleTypeRegEx:
			re, err := regexp2.Compile(d.Rule, regexp2.IgnoreCase)
			if err != nil {
				d.compileErr = err
				d.compiled = func(string) bool { return false }
				return
			}
			re.MatchTimeout = regexMatchTimeout
			d.compiled = func(s string) bool {
				ok, _ := re.MatchString(s)
				return ok
			}
		case RuleTypeWildcard:
			d.compiled = compileWildcard(d.Rule)
		}
	})
	return d.compileErr
}

func (d *Rule) IsMatch(domainName string) bool {
	switch d.Type {
	case RuleTypeDomain:
		return strings.EqualFold(domainName, d.Rule)

	case RuleTypeNamespace:
		if strings.EqualFold(domainName, d.Rule) {
			return true
		}

		ruleLen := len(d.Rule)
		domainLen := len(domainName)
		if domainLen < ruleLen+1 {
			return false
		}
		return domainName[domainLen-ruleLen-1] == '.' && strings.EqualFold(domainName[domainLen-ruleLen:], d.Rule)

	case RuleTypeWildcard:
		_ = d.Compile()
		return d.compiled(domainName)

	case RuleTypeRegEx:
		err := d.Compile()
		if err != nil {
			return false
		}
		return d.compiled(domainName)

	case RuleTypeSubnet, RuleTypeSubnet6, RuleTypeDSCP:
		return false
	}
	return false
}

// matchWildcard сопоставляет имя с шаблоном, где '*' — любая
// последовательность символов (в том числе пустая), '?' — ровно один
// символ, а все остальные символы, включая '.', сравниваются буквально.
func matchWildcard(pattern, name string) bool {
	p, n := 0, 0
	star, retry := -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, retry = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || asciiLower(pattern[p]) == asciiLower(name[n])):
			p++
			n++
		case star >= 0:
			// Откатываемся к последней звёздочке и отдаём ей ещё один символ.
			retry++
			p, n = star+1, retry
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

func asciiLower(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiLowerString(s string) string {
	for i := 0; i < len(s); i++ {
		if 'A' <= s[i] && s[i] <= 'Z' {
			b := make([]byte, len(s))
			copy(b, s[:i])
			for j := i; j < len(s); j++ {
				b[j] = asciiLower(s[j])
			}
			return string(b)
		}
	}
	return s
}

// compileWildcard выделяет частые формы wildcard (литерал, "*", "pre*suf", "*needle*")
// в быстрые строковые проверки без посимвольного бэктрекинга.
func compileWildcard(pattern string) func(string) bool {
	p := asciiLowerString(pattern)
	if strings.IndexByte(p, '?') < 0 {
		star := strings.IndexByte(p, '*')
		if star < 0 {
			return func(s string) bool { return asciiLowerString(s) == p }
		}
		if len(p) > 0 && strings.Trim(p, "*") == "" {
			return func(string) bool { return true }
		}
		pre, suf := p[:star], p[star+1:]
		if strings.IndexByte(suf, '*') < 0 {
			minLen := len(pre) + len(suf)
			return func(s string) bool {
				low := asciiLowerString(s)
				return len(low) >= minLen && strings.HasPrefix(low, pre) && strings.HasSuffix(low, suf)
			}
		}
		if len(p) >= 2 && p[0] == '*' && p[len(p)-1] == '*' {
			needle := p[1 : len(p)-1]
			if strings.IndexByte(needle, '*') < 0 {
				return func(s string) bool { return strings.Contains(asciiLowerString(s), needle) }
			}
		}
	}
	return func(s string) bool { return matchWildcard(p, s) }
}
