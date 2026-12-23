package subscriptions

import (
	"bufio"
	"bytes"
	"io"
	"strings"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

const maxFetchBytes = 32 * 1024 * 1024

type ruleKey struct {
	ruleType string
	rule     string
}

func ParseRules(list string) []*models.SubscriptionRule {
	rules, _, _ := parseAndRefresh(strings.NewReader(list), nil)
	return rules
}

func RefreshRules(list string, existing []*models.SubscriptionRule) []*models.SubscriptionRule {
	rules, _, _ := parseAndRefresh(strings.NewReader(list), existing)
	return rules
}

// scanLinesCRorLF splits input on either '\n' or '\r', matching strings.FieldsFunc(list, r=='\n'||r=='\r').
func scanLinesCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func parseAndRefresh(r io.Reader, existing []*models.SubscriptionRule) ([]*models.SubscriptionRule, bool, error) {
	var existingByRule map[string]*models.SubscriptionRule
	if len(existing) > 0 {
		existingByRule = make(map[string]*models.SubscriptionRule, len(existing))
		for _, rule := range existing {
			if rule == nil || rule.Rule == "" {
				continue
			}
			if _, exists := existingByRule[rule.Rule]; !exists {
				existingByRule[rule.Rule] = rule
			}
		}
	}

	rules := make([]*models.SubscriptionRule, 0, len(existing))
	seenRules := make(map[ruleKey]struct{}, len(existing))
	usedRuleIDs := make(map[[4]byte]struct{}, len(existing))
	var needID []*models.SubscriptionRule

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxFetchBytes)
	scanner.Split(scanLinesCRorLF)

	for scanner.Scan() {
		trimmedLine := bytes.TrimSpace(scanner.Bytes())
		if len(trimmedLine) == 0 || trimmedLine[0] == '#' {
			continue
		}

		for rest := trimmedLine; len(rest) > 0; {
			var part []byte
			if idx := bytes.IndexByte(rest, ','); idx >= 0 {
				part, rest = rest[:idx], rest[idx+1:]
			} else {
				part, rest = rest, nil
			}
			part = bytes.TrimSpace(part)
			if len(part) == 0 || part[0] == '#' {
				continue
			}

			line := string(part)
			ruleType := detectSubscriptionRuleType(line)
			if ruleType == "" {
				continue
			}
			key := ruleKey{ruleType: ruleType, rule: line}
			if _, exists := seenRules[key]; exists {
				continue
			}
			seenRules[key] = struct{}{}

			current := existingByRule[line]
			if current != nil && !current.ID.IsZero() && current.Type != "" {
				if _, dup := usedRuleIDs[current.ID]; !dup {
					usedRuleIDs[current.ID] = struct{}{}
					rules = append(rules, current)
					continue
				}
			}

			rule := &models.SubscriptionRule{Rule: line, Type: ruleType, Enable: true}
			if current != nil {
				rule.Enable = current.Enable
				if current.Type != "" {
					rule.Type = current.Type
				}
				if !current.ID.IsZero() {
					if _, dup := usedRuleIDs[current.ID]; !dup {
						usedRuleIDs[current.ID] = struct{}{}
						rule.ID = current.ID
					}
				}
			}
			if rule.ID.IsZero() {
				needID = append(needID, rule)
			}
			rules = append(rules, rule)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}

	for _, rule := range needID {
		rule.ID = nextUniqueRuleID(usedRuleIDs)
	}
	return rules, !sameRules(existing, rules), nil
}

type subscriptionRuleState struct {
	ID     intID.ID
	Enable bool
	Count  int
}

func sameRulesKey(rule *models.SubscriptionRule) ruleKey {
	if rule == nil {
		return ruleKey{}
	}

	ruleType := rule.Type
	if ruleType == "" {
		ruleType = detectSubscriptionRuleType(rule.Rule)
	}

	return ruleKey{ruleType: ruleType, rule: rule.Rule}
}

func sameRules(left, right []*models.SubscriptionRule) bool {
	if len(left) != len(right) {
		return false
	}
	if len(left) == 0 {
		return true
	}

	states := make(map[ruleKey]subscriptionRuleState, len(left))
	leftNilCount := 0
	for _, rule := range left {
		if rule == nil {
			leftNilCount++
			continue
		}

		key := sameRulesKey(rule)
		state := states[key]
		if state.Count > 0 && (state.ID != rule.ID || state.Enable != rule.Enable) {
			return false
		}
		state.ID = rule.ID
		state.Enable = rule.Enable
		state.Count++
		states[key] = state
	}

	rightNilCount := 0
	for _, rule := range right {
		if rule == nil {
			rightNilCount++
			continue
		}

		key := sameRulesKey(rule)
		state, exists := states[key]
		if !exists || state.Count == 0 {
			return false
		}
		if state.ID != rule.ID || state.Enable != rule.Enable {
			return false
		}
		state.Count--
		if state.Count == 0 {
			delete(states, key)
			continue
		}
		states[key] = state
	}

	return leftNilCount == rightNilCount && len(states) == 0
}

func detectSubscriptionRuleType(pattern string) string {
	p := strings.TrimSpace(pattern)

	if isValidSubnet6(p) {
		return models.RuleTypeSubnet6
	}
	if isValidSubnet(p) {
		return models.RuleTypeSubnet
	}
	if isValidNamespace(p) {
		return models.RuleTypeNamespace
	}
	if isValidWildcard(p) {
		return models.RuleTypeWildcard
	}
	if isValidRegex(p) {
		return models.RuleTypeRegEx
	}

	return ""
}

// EnsureUniqueRuleIDs выдаёт новые ID правилам с пустым или повторяющимся
// ID, не меняя исходные правила (см. intID.EnsureUnique).
func EnsureUniqueRuleIDs(rules []*models.SubscriptionRule) (result []*models.SubscriptionRule, fixed int) {
	return intID.EnsureUnique(rules,
		func(rule *models.SubscriptionRule) intID.ID { return rule.ID },
		(*models.SubscriptionRule).WithID)
}

func nextUniqueRuleID(used map[[4]byte]struct{}) intID.ID {
	for {
		candidate := intID.RandomID()
		if candidate.IsZero() {
			continue
		}
		if _, exists := used[candidate]; exists {
			continue
		}
		used[candidate] = struct{}{}
		return candidate
	}
}
