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
	rules, _, _ := parseAndRefresh(strings.NewReader(list), nil, nil)
	return rules
}

func RefreshRules(list string, existing []*models.SubscriptionRule) []*models.SubscriptionRule {
	rules, _, _ := parseAndRefresh(strings.NewReader(list), existing, nil)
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

func parseAndRefresh(r io.Reader, existing []*models.SubscriptionRule, overrides []models.SubscriptionOverride) ([]*models.SubscriptionRule, bool, error) {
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
	var overrideByRule map[string]models.SubscriptionOverride
	if len(overrides) > 0 {
		overrideByRule = make(map[string]models.SubscriptionOverride, len(overrides))
		for _, ov := range overrides {
			if ov.Rule == "" {
				continue
			}
			overrideByRule[ov.Rule] = ov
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
			} else if ov, ok := overrideByRule[line]; ok {
				if ov.Type != "" {
					rule.Type = ov.Type
				}
				if ov.Enable != nil {
					rule.Enable = *ov.Enable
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

// SyncOverrides обновляет список пользовательских правок (отключённые правила
// и переопределённые типы) по текущим правилам подписки, сохраняя правки для
// правил, которых сейчас нет в rules (например, до первого скачивания кэша).
func SyncOverrides(prev []models.SubscriptionOverride, rules []*models.SubscriptionRule) []models.SubscriptionOverride {
	order := make([]string, 0, len(prev))
	byRule := make(map[string]models.SubscriptionOverride, len(prev))
	upsert := func(ov models.SubscriptionOverride) {
		if _, exists := byRule[ov.Rule]; !exists {
			order = append(order, ov.Rule)
		}
		byRule[ov.Rule] = ov
	}

	for _, ov := range prev {
		if ov.Rule == "" {
			continue
		}
		norm := models.SubscriptionOverride{Rule: ov.Rule}
		if ov.Type != "" && ov.Type != detectSubscriptionRuleType(ov.Rule) {
			norm.Type = ov.Type
		}
		if ov.Enable != nil && !*ov.Enable {
			f := false
			norm.Enable = &f
		}
		if norm.Type == "" && norm.Enable == nil {
			continue
		}
		upsert(norm)
	}

	for _, rule := range rules {
		if rule == nil || rule.Rule == "" {
			continue
		}
		norm := models.SubscriptionOverride{Rule: rule.Rule}
		if rule.Type != "" && rule.Type != detectSubscriptionRuleType(rule.Rule) {
			norm.Type = rule.Type
		}
		if !rule.Enable {
			f := false
			norm.Enable = &f
		}
		if norm.Type == "" && norm.Enable == nil {
			delete(byRule, rule.Rule)
			continue
		}
		upsert(norm)
	}

	if len(byRule) == 0 {
		return nil
	}
	out := make([]models.SubscriptionOverride, 0, len(byRule))
	for _, key := range order {
		if ov, ok := byRule[key]; ok {
			out = append(out, ov)
		}
	}
	return out
}

// ApplyOverrides применяет пользовательские правки из rules.yaml к правилам подписки.
func ApplyOverrides(rules []*models.SubscriptionRule, overrides []models.SubscriptionOverride) []*models.SubscriptionRule {
	if len(rules) == 0 || len(overrides) == 0 {
		return rules
	}
	byRule := make(map[string]models.SubscriptionOverride, len(overrides))
	for _, ov := range overrides {
		if ov.Rule != "" {
			byRule[ov.Rule] = ov
		}
	}
	if len(byRule) == 0 {
		return rules
	}

	var out []*models.SubscriptionRule
	for i, rule := range rules {
		if rule == nil {
			continue
		}
		ov, ok := byRule[rule.Rule]
		if !ok {
			continue
		}
		wantType := rule.Type
		if ov.Type != "" {
			wantType = ov.Type
		}
		wantEnable := rule.Enable
		if ov.Enable != nil {
			wantEnable = *ov.Enable
		}
		if wantType == rule.Type && wantEnable == rule.Enable {
			continue
		}
		if out == nil {
			out = make([]*models.SubscriptionRule, len(rules))
			copy(out, rules)
		}
		copied := *rule
		copied.Type = wantType
		copied.Enable = wantEnable
		out[i] = &copied
	}
	if out == nil {
		return rules
	}
	return out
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
