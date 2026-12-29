//go:build testing

package netfilterTools

import (
	"reflect"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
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

func TestIPSetToLinkDSCPRules(t *testing.T) {
	mask := uint64(1<<26) | uint64(1<<46) | 1 // bit 0 must be ignored

	t.Run("IPv4 regular interface", func(t *testing.T) {
		fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
		ipt := iptables.NewIPTables(fake)
		nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt}
		r := &IPSetToLink{chainName: "MT_grp", ifaceName: "nwg0", ipsetName: "mt_grp", nh: nh, mark: 100}
		r.SetDSCPMask(mask)
		if err := r.insertIPTablesRules(ipt); err != nil {
			t.Fatalf("insertIPTablesRules: %v", err)
		}
		if err := ipt.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}

		wantFilter := [][]string{
			{"-o", "nwg0", "-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "ACCEPT"},
			{"-o", "nwg0", "-m", "mark", "--mark", "0x64", "-j", "ACCEPT"},
		}
		if got := fake.GetRules("filter", "MT_grp"); !reflect.DeepEqual(got, wantFilter) {
			t.Errorf("filter = %v, want %v", got, wantFilter)
		}
		wantNAT := [][]string{
			{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MASQUERADE"},
			{"-m", "mark", "--mark", "0x64", "-j", "MASQUERADE"},
		}
		if got := fake.GetRules("nat", "MT_grp"); !reflect.DeepEqual(got, wantNAT) {
			t.Errorf("nat = %v, want %v", got, wantNAT)
		}
		wantMangle := [][]string{
			{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
			{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MARK", "--set-mark", "100"},
			{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "CONNMARK", "--save-mark"},
			{"-d", "127.0.0.0/8", "-j", "RETURN"},
			{"-d", "169.254.0.0/16", "-j", "RETURN"},
			{"-d", "224.0.0.0/4", "-j", "RETURN"},
			{"-d", "240.0.0.0/4", "-j", "RETURN"},
			{"-m", "dscp", "--dscp", "26", "-j", "MARK", "--set-mark", "100"},
			{"-m", "dscp", "--dscp", "26", "-j", "CONNMARK", "--save-mark"},
			{"-m", "dscp", "--dscp", "46", "-j", "MARK", "--set-mark", "100"},
			{"-m", "dscp", "--dscp", "46", "-j", "CONNMARK", "--save-mark"},
		}
		if got := fake.GetRules("mangle", "MT_grp"); !reflect.DeepEqual(got, wantMangle) {
			t.Errorf("mangle = %v, want %v", got, wantMangle)
		}
	})

	t.Run("IPv6 blackhole", func(t *testing.T) {
		fake := iptables.NewFakeIPTables(iptables.ProtocolIPv6)
		ipt := iptables.NewIPTables(fake)
		nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables6: ipt}
		r := &IPSetToLink{chainName: "MT_bh", ifaceName: Blackhole, ipsetName: "mt_bh", nh: nh, mark: 101}
		r.SetDSCPMask(uint64(1 << 46))
		if err := r.insertIPTablesRules(ipt); err != nil {
			t.Fatalf("insertIPTablesRules: %v", err)
		}
		if err := ipt.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		if got := fake.GetRules("filter", "MT_bh"); len(got) != 0 {
			t.Errorf("filter = %v, want empty", got)
		}
		if got := fake.GetRules("nat", "MT_bh"); len(got) != 0 {
			t.Errorf("nat = %v, want empty", got)
		}
		wantMangle := [][]string{
			{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
			{"-m", "set", "--match-set", "mt_bh_6", "dst", "-j", "MARK", "--set-mark", "101"},
			{"-m", "set", "--match-set", "mt_bh_6", "dst", "-j", "CONNMARK", "--save-mark"},
			{"-d", "::1/128", "-j", "RETURN"},
			{"-d", "fe80::/10", "-j", "RETURN"},
			{"-d", "ff00::/8", "-j", "RETURN"},
			{"-m", "dscp", "--dscp", "46", "-j", "MARK", "--set-mark", "101"},
			{"-m", "dscp", "--dscp", "46", "-j", "CONNMARK", "--save-mark"},
		}
		if got := fake.GetRules("mangle", "MT_bh"); !reflect.DeepEqual(got, wantMangle) {
			t.Errorf("mangle = %v, want %v", got, wantMangle)
		}
	})
}

func TestRuleExists(t *testing.T) {
	want := &netlink.Rule{Mark: 0x4d616769, Table: 1298229097, SuppressPrefixlen: -1}
	reply := &netlink.Rule{Mark: 0x4d616769, Table: 254, IifName: "nwg0", SuppressPrefixlen: 0}

	existing := []netlink.Rule{
		{Mark: 0x4d616769, Table: 1298229097, SuppressPrefixlen: -1},
	}
	if !ruleExists(existing, want) {
		t.Error("expected main rule to match")
	}
	if ruleExists(existing, reply) {
		t.Error("did not expect reply rule to match when absent")
	}
	existing = append(existing, *reply)
	if !ruleExists(existing, reply) {
		t.Error("expected reply rule to match after adding")
	}
}

func TestRulesToRestore(t *testing.T) {
	mainRule := &netlink.Rule{Mark: 0x4d616769, Table: 1298229097, SuppressPrefixlen: -1}
	replyRule := &netlink.Rule{Mark: 0x4d616769, Table: 254, IifName: "nwg0", SuppressPrefixlen: 0}
	wantFakeIP := []*netlink.Rule{mainRule, replyRule}

	if got := rulesToRestore([]netlink.Rule{*mainRule, *replyRule}, wantFakeIP); len(got) != 0 {
		t.Errorf("all present: got %d rules to restore, want 0", len(got))
	}
	// Only reply rule missing: mainRule must not be touched.
	if got := rulesToRestore([]netlink.Rule{*mainRule}, wantFakeIP); !reflect.DeepEqual(got, []*netlink.Rule{replyRule}) {
		t.Errorf("only reply missing: got %v, want [replyRule]", got)
	}
	// Main rule missing while reply rule exists: both must be restored in order so reply stays ahead of main.
	if got := rulesToRestore([]netlink.Rule{*replyRule}, wantFakeIP); !reflect.DeepEqual(got, wantFakeIP) {
		t.Errorf("main missing: got %v, want [mainRule, replyRule]", got)
	}
}
