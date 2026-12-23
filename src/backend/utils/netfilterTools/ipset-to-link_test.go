//go:build testing

package netfilterTools

import (
	"reflect"
	"testing"

	"magitrickle/utils/iptables"
)

func TestIPSetToLinkRules(t *testing.T) {
	tests := []struct {
		name       string
		iface      string
		fakeIP     bool
		wantFilter [][]string
		wantNAT    [][]string
	}{
		{
			name:  "regular interface",
			iface: "nwg0",
			wantFilter: [][]string{
				{"-o", "nwg0", "-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "ACCEPT"},
			},
			wantNAT: [][]string{
				{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MASQUERADE"},
			},
		},
		{
			name:   "regular interface with fake IP",
			iface:  "nwg0",
			fakeIP: true,
			wantFilter: [][]string{
				{"-o", "nwg0", "-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "ACCEPT"},
				{"-o", "nwg0", "-m", "mark", "--mark", "0x64", "-j", "ACCEPT"},
			},
			wantNAT: [][]string{
				{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MASQUERADE"},
				{"-m", "mark", "--mark", "0x64", "-j", "MASQUERADE"},
			},
		},
		{
			name:       "blackhole skips filter ACCEPT and nat MASQUERADE",
			iface:      Blackhole,
			fakeIP:     true,
			wantFilter: [][]string{},
			wantNAT:    [][]string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
			ipt := iptables.NewIPTables(fake)
			nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt, FakeIP: tc.fakeIP}
			r := &IPSetToLink{
				chainName: "MT_grp",
				ifaceName: tc.iface,
				ipsetName: "mt_grp",
				nh:        nh,
				mark:      100,
			}
			if err := r.insertIPTablesRules(ipt); err != nil {
				t.Fatalf("insertIPTablesRules: %v", err)
			}
			if err := ipt.Commit(); err != nil {
				t.Fatalf("Commit: %v", err)
			}

			for _, table := range []string{"filter", "mangle", "nat"} {
				if !fake.ChainExists(table, "MT_grp") {
					t.Fatalf("%s MT_grp chain does not exist", table)
				}
			}
			if got := fake.GetRules("filter", "MT_grp"); !reflect.DeepEqual(got, tc.wantFilter) {
				t.Errorf("filter rules = %v, want %v", got, tc.wantFilter)
			}
			if got := fake.GetRules("nat", "MT_grp"); !reflect.DeepEqual(got, tc.wantNAT) {
				t.Errorf("nat rules = %v, want %v", got, tc.wantNAT)
			}
			wantMangle := [][]string{
				{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
				{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MARK", "--set-mark", "100"},
				{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "CONNMARK", "--save-mark"},
			}
			if got := fake.GetRules("mangle", "MT_grp"); !reflect.DeepEqual(got, wantMangle) {
				t.Errorf("mangle rules = %v, want %v", got, wantMangle)
			}
		})
	}
}
