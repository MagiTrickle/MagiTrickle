package netfilterTools

import (
	"testing"

	"magitrickle/utils/iptables"
)

func TestHostCIDRMatchesWrittenHost(t *testing.T) {
	cases := []struct{ cidr, bits, want uint8 }{
		{32, 32, 0},   // хост, прочитанный из ядра
		{0, 32, 0},    // хост, если ядро маску не вернуло
		{24, 32, 24},  // подсеть не трогаем
		{128, 128, 0}, // хост IPv6
		{64, 128, 64},
	}
	for _, c := range cases {
		if got := hostCIDR(c.cidr, c.bits); got != c.want {
			t.Errorf("hostCIDR(%d, %d) = %d, want %d", c.cidr, c.bits, got, c.want)
		}
	}
}

func TestIsOwnIPSetMatchesOnlyAppNames(t *testing.T) {
	for name, want := range map[string]bool{
		"mt_0a1b2c3d-0_4":     true,
		"mt_0a1b2c3d-1_6":     true,
		"mt_0a1b2c3d_4":       true, // старый формат без слота
		"mt_sub-0a1b2c3d_6":   true, // старый формат подписок
		"mt_vpn_hosts":        false,
		"mt_0a1b2c3d-0":       false,
		"mt_0A1B2C3D-0_4":     false,
		"other_0a1b2c3d-0_4":  false,
		"mt_0a1b2c3d-0_4_bak": false,
	} {
		if got := isOwnIPSet(name, "mt_"); got != want {
			t.Errorf("isOwnIPSet(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIPSetRespectsEnabledFamilies(t *testing.T) {
	ipt4 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv4})
	ipt6 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv6})

	v4Only := (&Helper{IpsetPrefix: "mt_", IPTables4: ipt4}).IPSet("g1-0")
	if !v4Only.ipv4 || v4Only.ipv6 {
		t.Fatalf("v4Only families = (%v, %v), want (true, false)", v4Only.ipv4, v4Only.ipv6)
	}
	v4Only.enabled.Store(true)
	if err := v4Only.AddIPv6Subnet(IPv6Subnet{Address: [16]byte{1}}, nil); err != nil {
		t.Fatalf("AddIPv6Subnet on v4-only set = %v, want nil", err)
	}
	if err := v4Only.DelIPv6Subnet(IPv6Subnet{Address: [16]byte{1}}); err != nil {
		t.Fatalf("DelIPv6Subnet on v4-only set = %v, want nil", err)
	}
	if list, err := v4Only.ListIPv6Subnets(); err != nil || list != nil {
		t.Fatalf("ListIPv6Subnets on v4-only set = (%v, %v), want (nil, nil)", list, err)
	}

	v6Only := (&Helper{IpsetPrefix: "mt_", IPTables6: ipt6}).IPSet("g1-1")
	if v6Only.ipv4 || !v6Only.ipv6 {
		t.Fatalf("v6Only families = (%v, %v), want (false, true)", v6Only.ipv4, v6Only.ipv6)
	}
	v6Only.enabled.Store(true)
	if err := v6Only.AddIPv4Subnet(IPv4Subnet{Address: [4]byte{1}}, nil); err != nil {
		t.Fatalf("AddIPv4Subnet on v6-only set = %v, want nil", err)
	}
	if err := v6Only.DelIPv4Subnet(IPv4Subnet{Address: [4]byte{1}}); err != nil {
		t.Fatalf("DelIPv4Subnet on v6-only set = %v, want nil", err)
	}
	if list, err := v6Only.ListIPv4Subnets(); err != nil || list != nil {
		t.Fatalf("ListIPv4Subnets on v6-only set = (%v, %v), want (nil, nil)", list, err)
	}

	if err := v4Only.Swap(v6Only); err == nil {
		t.Fatal("Swap with mismatched families = nil, want error")
	}
}
