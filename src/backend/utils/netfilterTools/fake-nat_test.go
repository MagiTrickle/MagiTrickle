//go:build testing

package netfilterTools

import (
	"net/netip"
	"reflect"
	"testing"

	"magitrickle/utils/iptables"
)

func TestFakeNAT(t *testing.T) {
	fakes := map[iptables.Protocol]*iptables.FakeIPTables{}
	nh := &Helper{ChainPrefix: "MT_"}
	for _, proto := range []iptables.Protocol{iptables.ProtocolIPv4, iptables.ProtocolIPv6} {
		fake := iptables.NewFakeIPTables(proto)
		fakes[proto] = fake
		ipt := iptables.NewIPTables(fake)
		for _, chain := range fakeNATHooks {
			fake.SetInitialRules("nat", chain, [][]string{{"-j", "FOREIGN"}})
			_ = ipt.RegisterChainPatch("nat", chain)
		}
		if proto == iptables.ProtocolIPv4 {
			nh.IPTables4 = ipt
		} else {
			nh.IPTables6 = ipt
		}
	}
	nat := nh.FakeNAT("FAKEIP", []netip.Prefix{netip.MustParsePrefix("198.19.0.0/16"), netip.MustParsePrefix("fd00::/112")})
	mapping := func(fake, real string) NATMapping {
		return NATMapping{Fake: netip.MustParseAddr(fake), Real: netip.MustParseAddr(real)}
	}
	expect := func(proto iptables.Protocol, chain string, want ...[]string) {
		t.Helper()
		if got := fakes[proto].GetRules("nat", chain); len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%v %s = %v, want %v", proto, chain, got, want)
		}
	}

	if err := nat.Add([]NATMapping{mapping("198.19.0.1", "192.0.2.1")}); err == nil {
		t.Error("Add before Enable must fail")
	}
	if err := nat.Enable(); err != nil {
		t.Fatal(err)
	}
	for _, chain := range fakeNATHooks {
		expect(iptables.ProtocolIPv4, chain, []string{"-d", "198.19.0.0/16", "-j", "MT_FAKEIP"}, []string{"-j", "FOREIGN"})
		expect(iptables.ProtocolIPv6, chain, []string{"-d", "fd00::/112", "-j", "MT_FAKEIP"}, []string{"-j", "FOREIGN"})
	}

	if err := nat.Add([]NATMapping{mapping("198.19.0.1", "192.0.2.1"), mapping("fd00::1", "2001:db8::1")}); err != nil {
		t.Fatal(err)
	}
	if err := nat.Add([]NATMapping{mapping("198.19.0.2", "192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	first := []string{"-d", "198.19.0.1/32", "-j", "DNAT", "--to-destination", "192.0.2.1"}
	second := []string{"-d", "198.19.0.2/32", "-j", "DNAT", "--to-destination", "192.0.2.1"}
	expect(iptables.ProtocolIPv4, "MT_FAKEIP", first, second)
	expect(iptables.ProtocolIPv6, "MT_FAKEIP", []string{"-d", "fd00::1/128", "-j", "DNAT", "--to-destination", "2001:db8::1"})

	// ndm переписал таблицу: общий Commit возвращает и дописанное на ходу.
	fakes[iptables.ProtocolIPv4].SetInitialRules("nat", "MT_FAKEIP", nil)
	if err := nh.IPTables4.Commit(); err != nil {
		t.Fatal(err)
	}
	expect(iptables.ProtocolIPv4, "MT_FAKEIP", first, second)

	if err := nat.Set([]NATMapping{mapping("198.19.0.2", "192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	expect(iptables.ProtocolIPv4, "MT_FAKEIP", second)
	expect(iptables.ProtocolIPv6, "MT_FAKEIP")

	if err := nat.Disable(); err != nil {
		t.Fatal(err)
	}
	for proto, fake := range fakes {
		for _, chain := range fakeNATHooks {
			expect(proto, chain, []string{"-j", "FOREIGN"})
		}
		if fake.ChainExists("nat", "MT_FAKEIP") {
			t.Errorf("%v: chain left behind", proto)
		}
	}
}
