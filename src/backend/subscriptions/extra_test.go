package subscriptions

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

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
	if !IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 0}, now) {
		t.Error("zero interval sub without rules should be due on cold start")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 0, Rules: []*models.SubscriptionRule{{Rule: "a.com"}}}, now) {
		t.Error("zero interval sub with loaded rules should not be due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 0, LastCheck: 1}, now) {
		t.Error("zero interval sub already checked should not be due")
	}
	if IsDue(&models.Subscription{Enable: true, URL: "https://a", Interval: 0, LastUpdate: 1}, now) {
		t.Error("zero interval sub already cached should not be due")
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

	// sameRules with nils, mismatched counts, duplicate identical keys, and conflicting states
	id1 := intID.ID{1}
	id2 := intID.ID{2}
	r1 := &models.SubscriptionRule{ID: id1, Rule: "a.com", Type: models.RuleTypeNamespace, Enable: true}
	r1Off := &models.SubscriptionRule{ID: id1, Rule: "a.com", Type: models.RuleTypeNamespace, Enable: false}
	r1NoType := &models.SubscriptionRule{ID: id1, Rule: "a.com", Enable: true}
	if sameRulesKey(nil) != (ruleKey{}) {
		t.Error("sameRulesKey(nil) != zero")
	}
	if !sameRules(nil, nil) {
		t.Error("sameRules(nil, nil) = false")
	}
	if !sameRules([]*models.SubscriptionRule{nil, r1}, []*models.SubscriptionRule{r1NoType, nil}) {
		t.Error("sameRules with nil and inferred type = false")
	}
	if !sameRules([]*models.SubscriptionRule{r1, r1}, []*models.SubscriptionRule{r1, r1}) {
		t.Error("sameRules with duplicate identical keys = false")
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

	// parseAndRefresh edge cases: nil/empty existing rules, zero ID with custom Type, empty Type with valid ID,
	// duplicate ID across two existing rules, and scanner error.
	existing := []*models.SubscriptionRule{
		nil,
		{Rule: ""},
		{ID: intID.ID{}, Rule: "zero-id.com", Type: models.RuleTypeDomain, Enable: false},
		{ID: id1, Rule: "no-type.com", Type: "", Enable: false},
		{ID: id2, Rule: "dup1.com", Type: models.RuleTypeNamespace, Enable: true},
		{ID: id2, Rule: "dup2.com", Type: models.RuleTypeNamespace, Enable: false},
	}
	got, _, err := parseAndRefresh(strings.NewReader("zero-id.com\nno-type.com\ndup1.com\ndup2.com\n"), existing, nil)
	if err != nil {
		t.Fatalf("parseAndRefresh: %v", err)
	}
	if len(got) != 4 || got[0].Type != models.RuleTypeDomain || got[0].Enable || got[0].ID.IsZero() {
		t.Fatalf("zero-id rule = %+v", got[0])
	}
	if got[1].ID != id1 || got[1].Type != models.RuleTypeNamespace || got[1].Enable {
		t.Fatalf("no-type rule = %+v", got[1])
	}
	if got[2].ID != id2 || got[3].ID == id2 || got[3].ID.IsZero() || got[3].Enable {
		t.Fatalf("dup rules = %+v, %+v", got[2], got[3])
	}
	if _, _, err := parseAndRefresh(errReader{}, nil, nil); err == nil {
		t.Fatal("parseAndRefresh with failing reader succeeded")
	}

	// SyncOverrides & ApplyOverrides edge cases
	disabled := false
	ov := SyncOverrides(
		[]models.SubscriptionOverride{
			{Rule: "stale.example", Enable: &disabled},
			{Rule: "re-enabled.example", Enable: &disabled},
			{Rule: "retyped.example", Type: models.RuleTypeDomain},
		},
		[]*models.SubscriptionRule{
			{ID: id1, Rule: "re-enabled.example", Type: models.RuleTypeNamespace, Enable: true},
			{ID: id2, Rule: "retyped.example", Type: models.RuleTypeDomain, Enable: true},
			{ID: intID.ID{9}, Rule: "newly-muted.example", Type: models.RuleTypeNamespace, Enable: false},
		},
	)
	if len(ov) != 3 || ov[0].Rule != "stale.example" || ov[1].Rule != "retyped.example" || ov[2].Rule != "newly-muted.example" {
		t.Fatalf("SyncOverrides = %+v", ov)
	}
	applied := ApplyOverrides([]*models.SubscriptionRule{
		{ID: id1, Rule: "newly-muted.example", Type: models.RuleTypeNamespace, Enable: true},
		{ID: id2, Rule: "retyped.example", Type: models.RuleTypeNamespace, Enable: true},
	}, ov)
	if applied[0].Enable || applied[1].Type != models.RuleTypeDomain {
		t.Fatalf("ApplyOverrides = %+v, %+v", applied[0], applied[1])
	}

	// validate.go edge cases
	if isValidSubnet6("2001:db8::/129") || isValidSubnet6("2001:db8::/abc") || isValidSubnet6("2001:db8::/12345") || isValidSubnet6("2001:db8::/") {
		t.Error("invalid IPv6 CIDR accepted")
	}
	if isValidIPv6("2001:db8::zzzz") || isValidIPv6("1.2.3.4") {
		t.Error("invalid IPv6 accepted")
	}
	for _, bad := range []string{"", "a b", "foo/bar", "a#b", "||ads.com^", "!comment", ";comment", "@@allow", "|pipe", "end|"} {
		if isValidRegex(bad) {
			t.Errorf("isValidRegex(%q) = true", bad)
		}
	}
	if isValidWildcard("") || isValidWildcard(".a") || isValidWildcard("a.") || isValidWildcard("a..b") || isValidWildcard("a**b") || isValidWildcard("a$b") {
		t.Error("invalid wildcard accepted")
	}
	if isValidDomain("a..b") || isValidDomain(".a.com") || isValidDomain("a.com.") {
		t.Error("invalid domain accepted")
	}

	// fetchStream edge cases: invalid URL, relative redirect, bad redirect location, BindToDevice on lo.
	if _, err := FetchList("not-a-url", ""); err == nil {
		t.Fatal("FetchList accepted invalid URL")
	}
	if _, err := FetchList("http://example.com/\x7f", ""); err == nil {
		t.Fatal("FetchList accepted URL with control char")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rel":
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusFound)
		case "/badloc":
			w.Header().Set("Location", "://bad")
			w.WriteHeader(http.StatusFound)
		case "/final":
			_, _ = w.Write([]byte("ok.example.com\n"))
		}
	}))
	defer srv.Close()

	if data, err := FetchList(srv.URL+"/rel", ""); err != nil || data != "ok.example.com\n" {
		t.Fatalf("relative redirect FetchList = (%q, %v)", data, err)
	}
	if _, err := FetchList(srv.URL+"/badloc", ""); err == nil {
		t.Fatal("bad redirect location succeeded")
	}
	// Dial via lo exercises SO_BINDTODEVICE control callback (succeeds as root or fails cleanly with EPERM).
	_, _, _, _ = FetchAndRefresh(context.Background(), srv.URL+"/final", "lo", nil, [32]byte{})
}
