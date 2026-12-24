//go:build testing

package netfilterTools

import (
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
)

func TestPortRemapInterceptAllScopeAndLifecycle(t *testing.T) {
	for _, proto := range []iptables.Protocol{iptables.ProtocolIPv4, iptables.ProtocolIPv6} {
		t.Run(strconv.Itoa(int(proto)), func(t *testing.T) {
			ipt, exec := newCountingIPTables(t, proto)
			if err := ipt.RegisterChainPatch("nat", "PREROUTING"); err != nil {
				t.Fatal(err)
			}
			helper := &Helper{ChainPrefix: "MT_"}
			if proto == iptables.ProtocolIPv4 {
				helper.IPTables4 = ipt
			} else {
				helper.IPTables6 = ipt
			}
			r := helper.PortRemap("DNSOR", 53, 3553, []netlink.Addr{{IPNet: mustCIDR("192.0.2.1/24")}, {IPNet: mustCIDR("2001:db8::1/64")}})
			config := DNSIntercept{Links: []string{"br0", "br1"}, Sources: []string{"192.0.2.2", "2001:db8::2"}}
			_ = r.SetInterception(config)
			_ = r.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00})
			if err := r.Enable(); err != nil {
				t.Fatal(err)
			}
			rules := exec.GetRules("nat", "MT_DNSOR")
			want := [][]string{{"-m", "mark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}, {"-i", "lo", "-j", "RETURN"}}
			source := "192.0.2.2"
			if proto == iptables.ProtocolIPv6 {
				source = "2001:db8::2"
			}
			want = append(want, []string{"-s", source, "-j", "RETURN"})
			for _, link := range config.Links {
				for _, protocol := range []string{"udp", "tcp"} {
					want = append(want, []string{"-i", link, "-p", protocol, "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"})
				}
			}
			if !reflect.DeepEqual(rules, want) {
				t.Fatalf("rules=%v want=%v", rules, want)
			}
			if err := ipt.Commit(); err != nil {
				t.Fatal(err)
			}
			if got := exec.GetRules("nat", "MT_DNSOR"); !reflect.DeepEqual(got, want) {
				t.Fatal("rebuild changed interception scope")
			}
			if err := r.SetInterception(DNSIntercept{}); err != nil {
				t.Fatal(err)
			}
			if len(exec.GetRules("nat", "MT_DNSOR")) != 3 {
				t.Fatal("disabling did not restore legacy destination rules")
			}
			if err := r.Disable(); err != nil {
				t.Fatal(err)
			}
			if exec.ChainExists("nat", "MT_DNSOR") || len(exec.GetRules("nat", "PREROUTING")) != 0 {
				t.Fatal("stop left interception rules")
			}
		})
	}
}

// This evaluator follows iptables jump/goto/RETURN semantics for the small
// dispatcher fixture. It checks packet outcomes, including the RETURN stack.
type dnsRoutingPacket struct {
	source, iface, protocol string
	port                    int
	routes                  []string
	foreign                 bool
}

func evaluateDNSRouting(t *testing.T, chains map[string][][]string, chain string, p *dnsRoutingPacket) {
	t.Helper()
	for _, rule := range chains[chain] {
		match := true
		jump := ""
		target := ""
		for i := 0; i < len(rule); i++ {
			switch rule[i] {
			case "-s":
				i++
				prefix, err := netip.ParsePrefix(rule[i])
				if err != nil {
					a := netip.MustParseAddr(rule[i])
					prefix = netip.PrefixFrom(a, a.BitLen())
				}
				match = match && prefix.Contains(netip.MustParseAddr(p.source))
			case "-i":
				i++
				match = match && p.iface == rule[i]
			case "-p":
				i++
				match = match && p.protocol == rule[i]
			case "--dport":
				i++
				port, _ := strconv.Atoi(rule[i])
				match = match && p.port == port
			case "-j", "-g":
				jump = rule[i]
				i++
				target = rule[i]
			default:
				t.Fatalf("unhandled test rule %v", rule)
			}
		}
		if !match {
			continue
		}
		switch target {
		case "RETURN":
			return
		case "ACCEPT":
			t.Fatal("dispatcher must never terminate foreign mangle rules")
		case "GROUP":
			p.routes = append(p.routes, "group")
		case "FOREIGN":
			p.foreign = true
		default:
			evaluateDNSRouting(t, chains, target, p)
		}
		if jump == "-g" {
			return
		}
	}
}

func TestDNSInterceptPreservesExcludedSourceRouting(t *testing.T) {
	router, fake := newTestRouter(t)
	route := testRoute(router.nh, "group")
	route.link = &fakeLink{chain: "GROUP"}
	router.active = []*Route{route}
	if err := router.SetDNSInterception(DNSIntercept{Links: []string{"br0"}, Sources: []string{"192.0.2.2", "2001:db8::/64"}}); err != nil {
		t.Fatal(err)
	}
	chains := map[string][][]string{"ROOT": {{"-j", "MT_ROUTING"}, {"-j", "FOREIGN"}}, "MT_ROUTING": fake.GetRules("mangle", "MT_ROUTING"), "MT_DNSRT": fake.GetRules("mangle", "MT_DNSRT")}
	for _, tc := range []struct {
		name, source, iface, protocol string
		port                          int
		routed                        bool
	}{
		{"external udp", "192.0.2.10", "br0", "udp", 53, false},
		{"external tcp", "192.0.2.10", "br0", "tcp", 53, false},
		{"local resolver bypass", "192.0.2.2", "br0", "udp", 53, true},
		{"other interface", "192.0.2.10", "br1", "udp", 53, true},
		{"non DNS", "192.0.2.10", "br0", "udp", 5353, true},
		{"normal application", "192.0.2.2", "br0", "tcp", 443, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &dnsRoutingPacket{source: tc.source, iface: tc.iface, protocol: tc.protocol, port: tc.port}
			evaluateDNSRouting(t, chains, "ROOT", p)
			if (len(p.routes) == 1) != tc.routed || len(p.routes) > 1 || !p.foreign {
				t.Fatalf("packet=%+v", p)
			}
		})
	}
	if err := router.SetDNSInterception(DNSIntercept{}); err != nil {
		t.Fatal(err)
	}
	if fake.ChainExists("mangle", "MT_DNSRT") || !reflect.DeepEqual(fake.GetRules("mangle", "MT_ROUTING"), [][]string{{"-j", "GROUP"}}) {
		t.Fatal("disabled mode did not remove extra dispatcher")
	}
}

func TestDNSInterceptPolicyAndFailedReconfigure(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	for _, hook := range routerHooks {
		_ = ipt.RegisterChainPatch(hook.table, hook.chain)
	}
	router.localAddrs = func() ([]net.Addr, error) { return []net.Addr{mustCIDR("192.0.2.1/24")}, nil }
	_ = router.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00})
	_ = router.SetDNSInterception(DNSIntercept{Links: []string{"br0"}, Sources: []string{"192.0.2.2"}})
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(exec.GetRules("mangle", "MT_DNSRT"), func(rule []string) bool {
		return reflect.DeepEqual(rule, []string{"-m", "mark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"})
	}) {
		t.Fatal("policy guard lost")
	}
	previous := exec.GetRules("mangle", "MT_ROUTING")
	exec.fail = true
	if err := router.SetDNSInterception(DNSIntercept{Links: []string{"br9"}}); err == nil {
		t.Fatal("accepted failed netfilter update")
	}
	exec.fail = false
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(exec.GetRules("mangle", "MT_ROUTING"), previous) {
		t.Fatal("failed update retained new desired rules")
	}
	if err := router.Disable(); err != nil {
		t.Fatal(err)
	}
	if exec.ChainExists("mangle", "MT_DNSRT") {
		t.Fatal("stop left auxiliary chain")
	}

}
