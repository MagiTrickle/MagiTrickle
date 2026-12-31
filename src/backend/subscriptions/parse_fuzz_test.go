package subscriptions

import (
	"strings"
	"testing"
)

func FuzzParseAndRefreshRules(f *testing.F) {
	f.Add("")
	f.Add("# comment\nexample.com\n*.wild.example.com\n203.0.113.0/24\n2001:db8::/48\n")
	f.Add("a.test, b.test, #inline\r\nc.test\ra.test\n")
	f.Add("^[a-z0-9]+\\.example\\.org$\n([broken\n192.0.2.1/33\n::1/129\n")

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64*1024 {
			return
		}
		rules := ParseRules(input)
		seen := make(map[ruleKey]struct{}, len(rules))
		seenIDs := make(map[[4]byte]struct{}, len(rules))
		for _, r := range rules {
			if r == nil {
				t.Fatal("ParseRules returned nil rule")
			}
			if r.ID.IsZero() {
				t.Fatalf("zero ID for rule %+v", r)
			}
			if _, dup := seenIDs[r.ID]; dup {
				t.Fatalf("duplicate rule ID %s", r.ID)
			}
			seenIDs[r.ID] = struct{}{}
			key := ruleKey{ruleType: r.Type, rule: r.Rule}
			if _, dup := seen[key]; dup {
				t.Fatalf("duplicate rule key %+v", key)
			}
			seen[key] = struct{}{}
		}
		// Refreshing with identical input must be idempotent (preserve IDs & report unchanged).
		refreshed, _, err := parseAndRefresh(strings.NewReader(input), rules, nil)
		if err != nil {
			t.Fatalf("parseAndRefresh failed: %v", err)
		}
		if !sameRules(rules, refreshed) {
			t.Fatalf("parseAndRefresh not idempotent: len %d vs %d", len(rules), len(refreshed))
		}
	})
}
