package rulesets

import (
	"testing"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

// TestMatcherAgreesWithRule сверяет индекс с построчной проверкой
// models.Rule.IsMatch, которой он заменяет.
func TestMatcherAgreesWithRule(t *testing.T) {
	rules := []struct{ ruleType, rule string }{
		{models.RuleTypeDomain, "exact.com"},
		{models.RuleTypeDomain, "Ya.Ru"},
		{models.RuleTypeNamespace, "example.com"},
		{models.RuleTypeNamespace, "Com.UA"},
		{models.RuleTypeWildcard, "*.cdn.net"},
		{models.RuleTypeWildcard, "*Video.Org"},
		{models.RuleTypeWildcard, "api?.service.io"},
		{models.RuleTypeRegEx, `^ads\d+\.tracker\.com$`},
	}
	names := []string{
		"exact.com", "EXACT.com", "www.exact.com", "exact.com.evil",
		"ya.ru", "Ya.ru", "yA.Ru",
		"example.com", "a.b.EXAMPLE.com", "notexample.com", "example.com.ru",
		"com.ua", "Shop.COM.ua", "ua",
		"a.cdn.net", "X.Y.CDN.NET", "cdn.net",
		"video.org", "myVideo.org", "a.video.org", "video.org.uk", "videoxorg",
		"xcdnxnet", "evil-cdn.net",
		"api1.service.io", "API1.Service.IO", "api.service.io",
		"ads42.tracker.com", "ADS42.Tracker.COM", "ads.tracker.com",
		"", "unrelated.net",
	}

	for _, r := range rules {
		var m Matcher
		m.add(intID.ID{}, r.ruleType, r.rule)
		rule := &models.Rule{Type: r.ruleType, Rule: r.rule, Enable: true}
		for _, name := range names {
			if got, want := m.Match(name), rule.IsMatch(name); got != want {
				t.Errorf("%s %q on %q: Match = %v, IsMatch = %v", r.ruleType, r.rule, name, got, want)
			}
		}
	}
}

func TestMatcherIndexesSimpleWildcards(t *testing.T) {
	var m Matcher
	m.add(intID.ID{}, models.RuleTypeWildcard, "*.cdn.net")
	m.add(intID.ID{}, models.RuleTypeWildcard, "*")
	m.add(intID.ID{}, models.RuleTypeWildcard, "api?.service.io")
	m.add(intID.ID{}, models.RuleTypeWildcard, "*.a*.io")

	if len(m.suffixes) != 2 || len(m.patterns) != 2 {
		t.Fatalf("suffixes = %v, patterns = %d; want 2 and 2", m.suffixes, len(m.patterns))
	}
	if !m.Match("anything") {
		t.Error(`"*" does not match everything`)
	}
}

func TestMatcherFindReportsMostSpecificRule(t *testing.T) {
	var m Matcher
	m.add(intID.ID{1}, models.RuleTypeNamespace, "google.com")
	m.add(intID.ID{2}, models.RuleTypeNamespace, "mail.google.com")
	m.add(intID.ID{3}, models.RuleTypeWildcard, "*google.com")
	m.add(intID.ID{4}, models.RuleTypeDomain, "exact.google.com")
	m.add(intID.ID{5}, models.RuleTypeRegEx, `^ads\d+\.net$`)
	m.add(intID.ID{6}, models.RuleTypeNamespace, "google.com")

	for name, want := range map[string]MatchedRule{
		"google.com":        {intID.ID{1}, models.RuleTypeNamespace, "google.com"},
		"x.mail.google.com": {intID.ID{2}, models.RuleTypeNamespace, "mail.google.com"},
		"notagoogle.com":    {intID.ID{3}, models.RuleTypeWildcard, "*google.com"},
		"exact.google.com":  {intID.ID{4}, models.RuleTypeDomain, "exact.google.com"},
		"ads42.net":         {intID.ID{5}, models.RuleTypeRegEx, `^ads\d+\.net$`},
	} {
		got, ok := m.Find(name)
		if !ok || got != want {
			t.Errorf("Find(%q) = %v, %v; want %v", name, got, ok, want)
		}
	}
	if _, ok := m.Find("example.org"); ok {
		t.Error("Find matched an unrelated name")
	}
}

func TestMatcherEqualIgnoresRuleIDs(t *testing.T) {
	var a, b Matcher
	a.add(intID.ID{1}, models.RuleTypeDomain, "example.com")
	b.add(intID.ID{2}, models.RuleTypeDomain, "Example.COM")
	if !a.Equal(&b) {
		t.Fatal("rule IDs and domain case must not make matchers different")
	}

	var nilMatcher *Matcher
	var empty Matcher
	if _, ok := nilMatcher.Find("example.com"); ok {
		t.Error("nil Matcher matched")
	}
	if !nilMatcher.Equal(nil) || !nilMatcher.Equal(&empty) || !empty.Equal(nil) || nilMatcher.Equal(&a) {
		t.Error("nil/empty Matcher.Equal mismatch")
	}
	if _, ok := FromGroup(&models.Group{Enable: false, Interface: "wg0"}); ok {
		t.Error("FromGroup returned ok for disabled group")
	}
	if _, ok := FromSubscription(&models.Subscription{Enable: false, Interface: "wg0"}); ok {
		t.Error("FromSubscription returned ok for disabled subscription")
	}
}
