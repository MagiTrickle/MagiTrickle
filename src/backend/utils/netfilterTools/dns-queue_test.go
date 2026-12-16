//go:build testing

package netfilterTools

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"magitrickle/utils/iptables"
)

// noConntrack imitates a kernel without xt_conntrack.
type noConntrack struct{ *iptables.FakeIPTables }

func (n noConntrack) Restore(data []byte) error {
	if bytes.Contains(data, []byte("conntrack")) {
		return errors.New("iptables: No chain/target/match by that name")
	}
	return n.FakeIPTables.Restore(data)
}

func TestDNSQueueRules(t *testing.T) {
	for _, tc := range []struct {
		name      string
		conntrack bool
		want      int
	}{{"conntrack", true, 4}, {"no conntrack", false, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
			fake.SetInitialRules("mangle", "POSTROUTING", [][]string{{"-j", "FOREIGN"}})
			var exe iptables.Executable = fake
			if !tc.conntrack {
				exe = noConntrack{fake}
			}
			ipt := iptables.NewIPTables(exe)
			_ = ipt.RegisterChainPatch("mangle", "POSTROUTING")
			q := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).DNSQueue("DNSQ", 3553)
			if err := q.Enable(); err != nil {
				t.Fatal(err)
			}

			rules := fake.GetRules("mangle", "MT_DNSQ")
			if len(rules) != tc.want {
				t.Fatalf("rules = %v, want %d", rules, tc.want)
			}
			for i, r := range rules {
				if got := strings.Contains(strings.Join(r, " "), "--ctorigdstport 53"); got != (i >= 2) {
					t.Errorf("rule %d = %v", i, r)
				}
			}
			if got := fake.GetRules("mangle", "POSTROUTING"); len(got) != 2 || got[1][1] != "MT_DNSQ" {
				t.Errorf("POSTROUTING = %v", got)
			}
		})
	}
}
