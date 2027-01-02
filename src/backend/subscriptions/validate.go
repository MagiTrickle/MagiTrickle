package subscriptions

import (
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/dlclark/regexp2"
)

const regexValidateTimeout = 50 * time.Millisecond

// regexCanaries are unrelated synthetic inputs that a valid domain regex must
// not match; matching any of them (or timing out) indicates a catch-all or
// catastrophic pattern.
var regexCanaries = []string{
	"",
	"a",
	"qx7vnb2mkl.invalid",
	"p4q8r2s6.z9y8x7w6v5.invalid",
}

func isDomainChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
}

func isValidWildcard(pattern string) bool {
	if len(pattern) == 0 || pattern[0] == '.' || pattern[len(pattern)-1] == '.' {
		return false
	}
	var prev byte
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if (c == '.' && prev == '.') || (c == '*' && prev == '*') {
			return false
		}
		if !isDomainChar(c) && c != '.' && c != '*' && c != '?' {
			return false
		}
		prev = c
	}
	return true
}

func isValidDomain(pattern string) bool {
	if len(pattern) == 0 || pattern[0] == '.' || pattern[len(pattern)-1] == '.' {
		return false
	}
	prevDot := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '.' {
			if prevDot {
				return false
			}
			prevDot = true
			continue
		}
		prevDot = false
		if !isDomainChar(c) {
			return false
		}
	}
	return true
}

func isValidNamespace(pattern string) bool {
	return isValidDomain(pattern)
}

func isValidSubnet(pattern string) bool {
	if len(pattern) < 7 || pattern[0] < '0' || pattern[0] > '9' {
		return false
	}
	if strings.IndexByte(pattern, '/') >= 0 {
		prefix, err := netip.ParsePrefix(pattern)
		return err == nil && prefix.Addr().Is4()
	}
	addr, err := netip.ParseAddr(pattern)
	return err == nil && addr.Is4()
}

func isValidSubnet6(pattern string) bool {
	if strings.IndexByte(pattern, ':') < 0 {
		return false
	}
	ip, mask, hasMask := strings.Cut(pattern, "/")
	if hasMask {
		prefix := toInt(mask)
		if prefix < 0 || prefix > 128 {
			return false
		}
	}
	return isValidIPv6(ip)
}

func isValidIPv6(ip string) bool {
	if strings.IndexByte(ip, ':') < 0 {
		return false
	}
	for i := 0; i < len(ip); i++ {
		c := ip[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == ':') {
			return false
		}
	}
	return true
}

// isValidRegex проверяет, годится ли строка из списка подписки как доменный regex.
// Отсекает пробелы и типовой мусор из чужих форматов (hosts, AdBlock, dnsmasq, комментарии),
// который иначе синтаксически валиден как regex и забивает Matcher.patterns.
func isValidRegex(pattern string) bool {
	if pattern == "" || strings.IndexFunc(pattern, unicode.IsSpace) >= 0 {
		return false
	}
	if strings.ContainsAny(pattern, "/#") || strings.Contains(pattern, "||") {
		return false
	}
	switch pattern[0] {
	case '!', ';', '@', '|':
		return false
	}
	if pattern[len(pattern)-1] == '|' {
		return false
	}
	re, err := regexp2.Compile(pattern, regexp2.IgnoreCase)
	if err != nil || re == nil {
		return false
	}
	re.MatchTimeout = regexValidateTimeout
	for _, canary := range regexCanaries {
		matched, err := re.MatchString(canary)
		if err != nil || matched {
			return false
		}
	}
	return true
}

func toInt(s string) int {
	if s == "" || len(s) > 4 {
		return -1
	}
	var n int
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}
