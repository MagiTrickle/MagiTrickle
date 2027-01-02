package rulesets

import (
	"slices"
	"strings"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

// Matcher проверяет доменное имя по доменным правилам набора.
//
// Правила domain, namespace и wildcard вида "*<суффикс>" разложены по
// хэш-множествам, и проверка имени стоит O(длины имени) независимо от
// числа правил — в подписках их бывают десятки тысяч. Все прочие правила
// проверяются по очереди через models.Rule.IsMatch.
//
// Значения индексов — ID правил: при дублях запоминается первое.
type Matcher struct {
	domains    map[string]intID.ID // domain: точное совпадение
	namespaces map[string]intID.ID // namespace: сам домен и все его поддомены
	suffixes   map[string]intID.ID // wildcard "*<суффикс>": любое имя с этим окончанием
	patterns   []*models.Rule      // всё, что не ускоряется индексом
}

// MatchedRule — правило, под которое подпало имя.
type MatchedRule struct {
	ID   intID.ID
	Type string
	Rule string
}

// Match сообщает, подпадает ли имя хотя бы под одно правило.
func (m *Matcher) Match(name string) bool {
	_, ok := m.Find(name)
	return ok
}

// Find возвращает правило, под которое подпадает имя. Из нескольких
// подходящих выбирается самое точное: domain, затем самый длинный
// namespace, затем самый длинный wildcard-суффикс, затем остальные по
// порядку.
func (m *Matcher) Find(name string) (MatchedRule, bool) {
	if m == nil {
		return MatchedRule{}, false
	}
	name = strings.ToLower(name)
	if id, ok := m.domains[name]; ok {
		return MatchedRule{ID: id, Type: models.RuleTypeDomain, Rule: name}, true
	}

	if len(m.namespaces) > 0 {
		for zone := name; ; {
			if id, ok := m.namespaces[zone]; ok {
				return MatchedRule{ID: id, Type: models.RuleTypeNamespace, Rule: zone}, true
			}
			dot := strings.IndexByte(zone, '.')
			if dot < 0 {
				break
			}
			zone = zone[dot+1:]
		}
	}

	if len(m.suffixes) > 0 {
		for i := 0; i <= len(name); i++ {
			if id, ok := m.suffixes[name[i:]]; ok {
				return MatchedRule{ID: id, Type: models.RuleTypeWildcard, Rule: "*" + name[i:]}, true
			}
		}
	}

	for _, rule := range m.patterns {
		if rule.IsMatch(name) {
			return MatchedRule{ID: rule.ID, Type: rule.Type, Rule: rule.Rule}, true
		}
	}
	return MatchedRule{}, false
}

// Equal сообщает, что два Matcher заведомо совпадают на любом имени.
// Сравнивается собранный индекс, а не исходные правила: порядок и дубли
// domain/namespace/wildcard-суффиксов не важны. false не означает, что
// поведение различается, — только что это не удалось доказать.
func (m *Matcher) Equal(other *Matcher) bool {
	if m == other {
		return true
	}
	if m == nil || other == nil {
		return m.empty() && other.empty()
	}
	return sameKeys(m.domains, other.domains) &&
		sameKeys(m.namespaces, other.namespaces) &&
		sameKeys(m.suffixes, other.suffixes) &&
		slices.EqualFunc(m.patterns, other.patterns, func(a, b *models.Rule) bool {
			return a.Type == b.Type && a.Rule == b.Rule
		})
}

func (m *Matcher) empty() bool {
	return m == nil || len(m.domains)+len(m.namespaces)+len(m.suffixes)+len(m.patterns) == 0
}

// reserve заранее выделяет память под хэш-таблицы индекса, чтобы не
// переаллоцировать их десяток раз при сборке больших подписок.
func (m *Matcher) reserve(domains, namespaces, suffixes int) {
	if domains > 0 && m.domains == nil {
		m.domains = make(map[string]intID.ID, domains)
	}
	if namespaces > 0 && m.namespaces == nil {
		m.namespaces = make(map[string]intID.ID, namespaces)
	}
	if suffixes > 0 && m.suffixes == nil {
		m.suffixes = make(map[string]intID.ID, suffixes)
	}
}

// suffixWildcard выделяет суффикс из wildcard-правила вида "*<суффикс>", которое попадает в индекс suffixes.
func suffixWildcard(rule string) (string, bool) {
	suffix, ok := strings.CutPrefix(rule, "*")
	return suffix, ok && !strings.ContainsAny(suffix, "*?")
}

// add добавляет правило в индекс, а если индекс его не ускоряет — в
// patterns, где оно проверяется через models.Rule.IsMatch.
func (m *Matcher) add(id intID.ID, ruleType, rule string) {
	switch ruleType {
	case models.RuleTypeDomain:
		put(&m.domains, strings.ToLower(rule), id)
		return
	case models.RuleTypeNamespace:
		put(&m.namespaces, strings.ToLower(rule), id)
		return
	case models.RuleTypeWildcard:
		if suffix, ok := suffixWildcard(rule); ok {
			put(&m.suffixes, strings.ToLower(suffix), id)
			return
		}
	}
	m.patterns = append(m.patterns, &models.Rule{ID: id, Type: ruleType, Rule: rule, Enable: true})
}

func put(set *map[string]intID.ID, key string, id intID.ID) {
	if *set == nil {
		*set = make(map[string]intID.ID)
	}
	if _, ok := (*set)[key]; !ok {
		(*set)[key] = id
	}
}

// sameKeys сравнивает только ключи: ID правил на то, какие имена подпадают
// под набор, не влияют, и смена ID не должна стоить ресинка маршрута.
func sameKeys(a, b map[string]intID.ID) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if _, ok := b[key]; !ok {
			return false
		}
	}
	return true
}
