package subscriptions

import (
	"testing"
	"time"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

func TestIsDueAndSameRulesAndValidateEdgeCases(t *testing.T) {
	now := time.Unix(1000, 0)

	// IsDue boundary conditions
	if IsDue(nil, now) {
		t.Error("IsDue(nil) = true")
	}
	if IsDue(&models.Subscription{Enable: false, URL: "https://a", Interval: 60}, now) {
		t.Error("disabled sub due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "", Interval: 60}, now) {
		t.Error("empty URL due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 0}, now) {
		t.Error("zero interval due")
	}
	if !IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 60}, now) {
		t.Error("never-checked sub not due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 60, LastUpdate: 941}, now) {
		t.Error("sub checked 59s ago should not be due")
	}
	if !IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 60, LastUpdate: 940}, now) {
		t.Error("sub checked exactly 60s ago should be due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 60, LastUpdate: 500, LastCheck: 950}, now) {
		t.Error("sub with recent LastCheck should not be due")
	}

	// sameRules with nils, mismatched counts, and duplicate keys with different states
	id1 := intID.ID{1}
	id2 := intID.ID{2}
	r1 := &models.SubscriptionRule{ID: id1, Rule: "a.com", Type: models.RuleTypeNamespace, Enable: true}
	r1Off := &models.SubscriptionRule{ID: id1, Rule: "a.com", Type: models.RuleTypeNamespace, Enable: false}
	r1NoType := &models.SubscriptionRule{ID: id1, Rule: "a.com", Enable: true}
	if !sameRules(nil, nil) {
		t.Error("sameRules(nil, nil) = false")
	}
	if !sameRules([]*models.SubscriptionRule{nil, r1}, []*models.SubscriptionRule{r1NoType, nil}) {
		t.Error("sameRules with nil and inferred type = false")
	}
	if sameRules([]*models.SubscriptionRule{r1, r1Off}, []*models.SubscriptionRule{r1, r1Off}) {
		t.Error("sameRules with conflicting duplicate keys returned true")
	}
	if sameRules([]*models.SubscriptionRule{r1}, []*models.SubscriptionRule{&models.SubscriptionRule{ID: id2, Rule: "a.com", Type: models.RuleTypeNamespace, Enable: true}}) {
		t.Error("sameRules ignored ID mismatch")
	}
	if sameRules([]*models.SubscriptionRule{r1}, []*models.SubscriptionRule{nil}) {
		t.Error("sameRules matched rule with nil")
	}

	// validate.go edge cases
	if isValidSubnet6("2001:db8::/129") || isValidSubnet6("2001:db8::/abc") || isValidSubnet6("2001:db8::/12345") || isValidSubnet6("2001:db8::/") {
		t.Error("invalid IPv6 CIDR accepted")
	}
	if isValidIPv6("2001:db8::zzzz") {
		t.Error("non-hex IPv6 accepted")
	}
	for _, bad := range []string{"", "a b", "foo/bar", "a#b", "||ads.com^", "!comment", ";comment", "@@allow", "|pipe", "end|"} {
		if isValidRegex(bad) {
			t.Errorf("isValidRegex(%q) = true", bad)
		}
	}
	if isValidWildcard("a..b") || isValidWildcard("a**b") || isValidWildcard("a$b") {
		t.Error("invalid wildcard accepted")
	}
	if isValidDomain("a..b") || isValidDomain(".a.com") || isValidDomain("a.com.") {
		t.Error("invalid domain accepted")
	}
}
