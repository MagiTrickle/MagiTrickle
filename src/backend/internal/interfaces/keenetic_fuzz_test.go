//go:build entware_kn

package interfaces

import (
	"sort"
	"testing"

	"magitrickle/models"
)

func FuzzParseKeeneticPolicies(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"Policy0":{"description":"VPN","mark":"fffffd00"},"Policy1":{"description":"","mark":256}}`))
	f.Add([]byte(`{"Policy0":{"description":null,"mark":null}}`))
	f.Add([]byte(`{"status":[{"status":"error"}]}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		policies, err := ParseKeeneticPolicies(data)
		if err != nil {
			return
		}
		if !sort.SliceIsSorted(policies, func(i, j int) bool { return policies[i].ID < policies[j].ID }) {
			t.Fatalf("policies not sorted by ID: %+v", policies)
		}
		for _, p := range policies {
			if err := models.ValidateKeeneticPolicyID(p.ID, true); err != nil {
				t.Fatalf("invalid policy ID returned: %q (%v)", p.ID, err)
			}
			if p.Mark&^keeneticPolicyMarkMask != 0 {
				t.Fatalf("policy %q mark 0x%x exceeds 28-bit mask", p.ID, p.Mark)
			}
		}
	})
}
