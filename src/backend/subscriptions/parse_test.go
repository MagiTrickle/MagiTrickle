package subscriptions

import (
	"slices"
	"strings"
	"testing"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

func TestRefreshRulesPreservesExistingOverrides(t *testing.T) {
	existing := []*models.SubscriptionRule{
		{
			ID:     intID.ID{0xaa, 0xbb, 0xcc, 0xdd},
			Rule:   "example.com",
			Type:   models.RuleTypeDomain,
			Enable: false,
		},
		{
			ID:     intID.ID{0x11, 0x22, 0x33, 0x44},
			Rule:   "*.example.org",
			Type:   models.RuleTypeWildcard,
			Enable: true,
		},
	}

	refreshed, _, err := parseAndRefresh(strings.NewReader("example.com\nsub.example.net\n"), existing)
	if err != nil {
		t.Fatalf("parseAndRefresh: %v", err)
	}
	if len(refreshed) != 2 {
		t.Fatalf("expected 2 refreshed rules, got %d", len(refreshed))
	}

	if refreshed[0].Rule != "example.com" {
		t.Fatalf("expected first rule to stay aligned with parsed order, got %q", refreshed[0].Rule)
	}
	if refreshed[0].ID != existing[0].ID {
		t.Fatalf("expected existing ID to be preserved, got %s want %s", refreshed[0].ID.String(), existing[0].ID.String())
	}
	if refreshed[0].Type != existing[0].Type {
		t.Fatalf("expected existing type to be preserved, got %q want %q", refreshed[0].Type, existing[0].Type)
	}
	if refreshed[0].Enable != existing[0].Enable {
		t.Fatalf("expected existing enabled flag to be preserved, got %v want %v", refreshed[0].Enable, existing[0].Enable)
	}

	if refreshed[1].Rule != "sub.example.net" {
		t.Fatalf("expected second parsed rule to be kept, got %q", refreshed[1].Rule)
	}
	if refreshed[1].ID.IsZero() {
		t.Fatal("expected new rule to receive an ID")
	}
	if refreshed[1].Enable != true {
		t.Fatalf("expected new rule to default to enabled, got %v", refreshed[1].Enable)
	}
}

func TestSameRulesIgnoresOrder(t *testing.T) {
	left := []*models.SubscriptionRule{
		{ID: intID.ID{0x01, 0x02, 0x03, 0x04}, Rule: "example.com", Type: models.RuleTypeDomain, Enable: true},
		{ID: intID.ID{0x05, 0x06, 0x07, 0x08}, Rule: "*.example.org", Type: models.RuleTypeWildcard, Enable: false},
	}
	right := []*models.SubscriptionRule{
		{ID: intID.ID{0x05, 0x06, 0x07, 0x08}, Rule: "*.example.org", Type: models.RuleTypeWildcard, Enable: false},
		{ID: intID.ID{0x01, 0x02, 0x03, 0x04}, Rule: "example.com", Type: models.RuleTypeDomain, Enable: true},
	}

	if !sameRules(left, right) {
		t.Fatal("expected rule comparison to ignore order for equal content")
	}
}

func TestEnsureUniqueRuleIDsDoesNotModifySharedRules(t *testing.T) {
	shared := &models.SubscriptionRule{ID: intID.ID{1}, Rule: "a.com"}
	rules := []*models.SubscriptionRule{
		shared,
		{ID: intID.ID{1}, Rule: "b.com"},
		{Rule: "c.com"},
	}
	original := slices.Clone(rules)

	fixed, count := EnsureUniqueRuleIDs(rules)
	if count != 2 {
		t.Fatalf("fixed %d rules, want 2", count)
	}
	seen := map[intID.ID]bool{}
	for _, rule := range fixed {
		if rule.ID.IsZero() || seen[rule.ID] {
			t.Fatalf("rule %q has zero or duplicate ID %s", rule.Rule, rule.ID)
		}
		seen[rule.ID] = true
	}
	if !slices.Equal(rules, original) || rules[1].ID != (intID.ID{1}) || !rules[2].ID.IsZero() {
		t.Error("input slice or its rules were modified in place")
	}
	if fixed[0] != shared {
		t.Error("rule with a valid ID was copied needlessly")
	}
}

func TestParseRulesWildcardBeforeRegexAndSkipsGarbage(t *testing.T) {
	input := strings.Join([]string{
		"# comment with, comma",
		"example.com, *.example.org",
		"ad*.example.com",
		"a?b.example.net",
		"192.168.1.0/24",
		"2001:db8::/32",
		`^ad\d+\.example\.com$`,
		`(^|\.)youtube\.com$`,
		`(?:foo|bar)\.site\.ru`,
		// Неподдерживаемые форматы и мусор — должны быть отброшены, а не стать regex.
		"0.0.0.0 ad.example.com",
		"127.0.0.1\ttracker.example.com",
		"||ad.example.com^",
		"@@||good.example.com^",
		"example.com##.banner",
		"! Title: EasyList",
		"; zone comment",
		"address=/example.com/0.0.0.0",
		"https://example.com/list.txt",
		"foo|bar|",
		"|foo|bar",
		"[unclosed",
	}, "\n")

	got := ParseRules(input)
	want := []struct {
		rule     string
		ruleType string
	}{
		{"example.com", models.RuleTypeNamespace},
		{"*.example.org", models.RuleTypeWildcard},
		{"ad*.example.com", models.RuleTypeWildcard},
		{"a?b.example.net", models.RuleTypeWildcard},
		{"192.168.1.0/24", models.RuleTypeSubnet},
		{"2001:db8::/32", models.RuleTypeSubnet6},
		{`^ad\d+\.example\.com$`, models.RuleTypeRegEx},
		{`(^|\.)youtube\.com$`, models.RuleTypeRegEx},
		{`(?:foo|bar)\.site\.ru`, models.RuleTypeRegEx},
	}

	if len(got) != len(want) {
		for i, r := range got {
			t.Logf("got[%d] = %q (%q)", i, r.Rule, r.Type)
		}
		t.Fatalf("parsed %d rules, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Rule != w.rule || got[i].Type != w.ruleType {
			t.Errorf("got[%d] = (%q, %q), want (%q, %q)", i, got[i].Rule, got[i].Type, w.rule, w.ruleType)
		}
	}
}

func TestPlanRefreshReusesUnchangedRulesAndHandlesLineEndings(t *testing.T) {
	first := &models.SubscriptionRule{ID: intID.ID{1, 2, 3, 4}, Rule: "1password.com", Type: models.RuleTypeNamespace, Enable: true}
	second := &models.SubscriptionRule{ID: intID.ID{5, 6, 7, 8}, Rule: "192.168.1.0/24", Type: models.RuleTypeSubnet, Enable: false}
	existing := []*models.SubscriptionRule{first, second}

	// Reordered with mixed \r and \r\n endings: unchanged content must report changed=false and reuse pointers.
	refreshed, changed, err := parseAndRefresh(strings.NewReader("192.168.1.0/24\r1password.com\r\n"), existing)
	if err != nil {
		t.Fatalf("parseAndRefresh: %v", err)
	}
	if changed {
		t.Fatal("parseAndRefresh changed = true for reordered identical list, want false")
	}
	if len(refreshed) != 2 || refreshed[0] != second || refreshed[1] != first {
		t.Fatalf("expected existing rule pointers to be reused, got %#v", refreshed)
	}

	// Adding a new rule keeps existing pointers and assigns a fresh non-zero unique ID to the new rule.
	refreshed, changed, err = parseAndRefresh(strings.NewReader("new.example.com\n1password.com\n192.168.1.0/24\n"), existing)
	if err != nil {
		t.Fatalf("parseAndRefresh: %v", err)
	}
	if !changed {
		t.Fatal("parseAndRefresh changed = false after adding a rule")
	}
	if len(refreshed) != 3 || refreshed[1] != first || refreshed[2] != second {
		t.Fatalf("existing rules were not preserved: %#v", refreshed)
	}
	if refreshed[0].ID.IsZero() || refreshed[0].ID == first.ID || refreshed[0].ID == second.ID {
		t.Fatalf("invalid generated ID for new rule: %s", refreshed[0].ID)
	}
}

func TestDetectSubscriptionRuleTypeEdgeCases(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"1password.com", models.RuleTypeNamespace},
		{"192.168.1.1", models.RuleTypeSubnet},
		{"192.168.1.0/24", models.RuleTypeSubnet},
		{"256.1.1.1", models.RuleTypeNamespace}, // invalid IPv4 octet, valid domain characters
		{"192.168.1.0/33", ""},                  // slash is rejected by domain/wildcard/regex
		{"2001:db8::/32", models.RuleTypeSubnet6},
		{"2001:db8::1", models.RuleTypeSubnet6},
		{"2001:db8::/129", ""},
		{"a..b.com", models.RuleTypeRegEx}, // invalid domain/wildcard, valid regex
		{"a**b.com", ""},                   // invalid wildcard and invalid regex
	}
	for _, tt := range tests {
		if got := detectSubscriptionRuleType(tt.input); got != tt.want {
			t.Errorf("detectSubscriptionRuleType(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
	if isValidDomain("a..b.com") || isValidWildcard("a..b.com") || isValidWildcard("a**b.com") {
		t.Fatal("invalid domain/wildcard patterns were accepted")
	}
}

func TestValidateRejectsCatchAllRegex(t *testing.T) {
	for _, pat := range []string{".*", ".+", "^.*$", ".", "[a-z]", `[a-z0-9.-]+`, `a?`, `^`, `$`, `\.`, `(?:|foo)`} {
		if isValidRegex(pat) {
			t.Errorf("isValidRegex(%q) = true, want false", pat)
		}
	}
	for _, pat := range []string{`^ad\d+\.example\.com$`, `(^|\.)youtube\.com$`, `(?:foo|bar)\.site\.ru`} {
		if !isValidRegex(pat) {
			t.Errorf("isValidRegex(%q) = false, want true", pat)
		}
	}
}
