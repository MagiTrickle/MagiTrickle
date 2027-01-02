//go:build testing

package netfilterTools

import (
	"errors"
	"net"
	"net/netip"
	"reflect"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
)

func mustCIDR(s string) *net.IPNet {
	ip, ipnet, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	ipnet.IP = ip
	return ipnet
}

func TestIPSetToLinkRouteGuardUsesFull32BitMark(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt, FakeIP: true}
	r := &IPSetToLink{
		chainName:  "MT_grp",
		ifaceName:  "nwg0",
		ipsetName:  "mt_grp",
		nh:         nh,
		mark:       0x4d616769, // default StartMarkTableIndex: has bits above 0x0fffffff
		routeGuard: true,
	}
	if err := r.insertIPTablesRules(ipt); err != nil {
		t.Fatalf("insertIPTablesRules: %v", err)
	}
	if err := ipt.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	wantFilter := [][]string{
		{"-m", "connmark", "!", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-o", "nwg0", "-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "ACCEPT"},
		{"-o", "nwg0", "-m", "mark", "--mark", "0x4d616769", "-j", "ACCEPT"},
	}
	if got := fake.GetRules("filter", "MT_grp"); !reflect.DeepEqual(got, wantFilter) {
		t.Errorf("filter rules = %v, want %v", got, wantFilter)
	}
	wantNAT := [][]string{
		{"-m", "connmark", "!", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_grp_4", "dst", "-j", "MASQUERADE"},
		{"-m", "mark", "--mark", "0x4d616769", "-j", "MASQUERADE"},
	}
	if got := fake.GetRules("nat", "MT_grp"); !reflect.DeepEqual(got, wantNAT) {
		t.Errorf("nat rules = %v, want %v", got, wantNAT)
	}
}

func TestRouterPolicyModesAndLocalAddrRefresh(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt}
	router := nh.Router("ROUTING")
	addrs := []net.Addr{
		mustCIDR("192.168.1.1/24"),
		mustCIDR("127.0.0.1/8"),
		mustCIDR("192.168.1.1/24"), // duplicate must be deduplicated
		mustCIDR("fe80::1/64"),     // IPv6 ignored for IPv4 table
	}
	router.localAddrs = func() ([]net.Addr, error) { return addrs, nil }
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}

	g1 := testRoute(nh, "g1")
	g2 := testRoute(nh, "g2")
	router.active = []*Route{g1, g2}
	if err := router.dispatch(router.active); err != nil {
		t.Fatal(err)
	}

	// Include mode
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00}); err != nil {
		t.Fatalf("SetPolicy include: %v", err)
	}
	wantMangleInclude := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-d", "127.0.0.1/32", "-j", "RETURN"},
		{"-d", "192.168.1.1/32", "-j", "RETURN"},
		{"-m", "mark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"},
		{"-j", "MT_g1"},
		{"-j", "MT_g2"},
	}
	if got := exec.GetRules("mangle", "MT_ROUTING"); !reflect.DeepEqual(got, wantMangleInclude) {
		t.Errorf("include mangle MT_ROUTING = %v, want %v", got, wantMangleInclude)
	}
	wantJumps := [][]string{{"-j", "MT_g1"}, {"-j", "MT_g2"}}
	if got := exec.GetRules("filter", "MT_ROUTING"); !reflect.DeepEqual(got, wantJumps) {
		t.Errorf("include filter MT_ROUTING = %v, want %v", got, wantJumps)
	}

	// RefreshPolicy with unchanged local addresses must not commit iptables.
	before := exec.restores
	if err := router.RefreshPolicy(); err != nil {
		t.Fatalf("RefreshPolicy unchanged: %v", err)
	}
	if exec.restores != before {
		t.Errorf("RefreshPolicy with unchanged addrs caused %d restores", exec.restores-before)
	}

	// RefreshPolicy with changed local addresses updates mangle MT_ROUTING.
	addrs = append(addrs, mustCIDR("10.0.0.1/24"))
	if err := router.RefreshPolicy(); err != nil {
		t.Fatalf("RefreshPolicy changed: %v", err)
	}
	if exec.restores != before+1 {
		t.Errorf("RefreshPolicy with changed addrs caused %d restores, want 1", exec.restores-before)
	}
	if got := exec.GetRules("mangle", "MT_ROUTING")[1]; !reflect.DeepEqual(got, []string{"-d", "10.0.0.1/32", "-j", "RETURN"}) {
		t.Errorf("updated first local addr rule = %v", got)
	}

	// Exclude mode with zero mark (valid!)
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0}); err != nil {
		t.Fatalf("SetPolicy exclude 0: %v", err)
	}
	gotMangle := exec.GetRules("mangle", "MT_ROUTING")
	if got := gotMangle[4]; !reflect.DeepEqual(got, []string{"-m", "mark", "--mark", "0x0/0xfffffff", "-j", "RETURN"}) {
		t.Errorf("exclude mark 0 rule = %v", got)
	}

	// Closed scope (None) requires no local addresses and closes all hooks.
	router.localAddrs = func() ([]net.Addr, error) { return nil, errors.New("should not be called") }
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err != nil {
		t.Fatalf("SetPolicy none: %v", err)
	}
	for _, hook := range routerHooks {
		if got := exec.GetRules(hook.table, "MT_ROUTING"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
			t.Errorf("none %s MT_ROUTING = %v, want [[-j RETURN]]", hook.table, got)
		}
	}

	// All mode (exclude + confirmed absent policy) fails if localAddrs fails.
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficAll}); err == nil {
		t.Fatal("SetPolicy all with failing localAddrs succeeded, want error")
	}

	// Off mode restores plain route jumps.
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficOff}); err != nil {
		t.Fatalf("SetPolicy off: %v", err)
	}
	for _, hook := range routerHooks {
		if got := exec.GetRules(hook.table, "MT_ROUTING"); !reflect.DeepEqual(got, wantJumps) {
			t.Errorf("off %s MT_ROUTING = %v, want %v", hook.table, got, wantJumps)
		}
	}
}

func TestPortRemapPolicyGuards(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	_ = ipt.RegisterChainPatch("nat", "PREROUTING")
	pr := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).PortRemap("DNSOR", 53, 3553, []netlink.Addr{
		{IPNet: mustCIDR("192.168.1.1/24")},
	})
	if err := pr.Enable(); err != nil {
		t.Fatal(err)
	}

	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00}); err != nil {
		t.Fatal(err)
	}
	got := fake.GetRules("nat", "MT_DNSOR")
	if len(got) != 3 || !reflect.DeepEqual(got[0], []string{"-m", "mark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("include MT_DNSOR = %v", got)
	}

	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0xffffd01}); err != nil {
		t.Fatal(err)
	}
	got = fake.GetRules("nat", "MT_DNSOR")
	if len(got) != 3 || !reflect.DeepEqual(got[0], []string{"-m", "mark", "--mark", "0xffffd01/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("exclude MT_DNSOR = %v", got)
	}

	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("nat", "MT_DNSOR"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("none MT_DNSOR = %v", got)
	}

	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficOff}); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("nat", "MT_DNSOR"); len(got) != 2 {
		t.Fatalf("off MT_DNSOR len = %d, want 2", len(got))
	}
}

func TestPortRemapForceRemap(t *testing.T) {
	fake4 := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt4 := iptables.NewIPTables(fake4)
	_ = ipt4.RegisterChainPatch("nat", "PREROUTING")
	fake6 := iptables.NewFakeIPTables(iptables.ProtocolIPv6)
	ipt6 := iptables.NewIPTables(fake6)
	_ = ipt6.RegisterChainPatch("nat", "PREROUTING")

	pr := (&Helper{ChainPrefix: "MT_", IPTables4: ipt4, IPTables6: ipt6}).PortRemap("DNSOR", 53, 3553, []netlink.Addr{
		{IPNet: mustCIDR("192.168.1.1/24")},
	})
	pr.SetForceRemap(
		[]string{"br0", "", "br1"},
		[]netip.Prefix{netip.MustParsePrefix("8.8.8.8/32"), netip.MustParsePrefix("2001:4860:4860::/48")},
	)
	if err := pr.Enable(); err != nil {
		t.Fatal(err)
	}

	wantV4 := [][]string{
		{"-p", "tcp", "-d", "192.168.1.1", "--dport", "53", "-j", "DNAT", "--to-destination", ":3553"},
		{"-p", "udp", "-d", "192.168.1.1", "--dport", "53", "-j", "DNAT", "--to-destination", ":3553"},
		{"-d", "10.0.0.0/8", "-j", "RETURN"},
		{"-d", "100.64.0.0/10", "-j", "RETURN"},
		{"-d", "169.254.0.0/16", "-j", "RETURN"},
		{"-d", "172.16.0.0/12", "-j", "RETURN"},
		{"-d", "192.168.0.0/16", "-j", "RETURN"},
		{"-d", "224.0.0.0/3", "-j", "RETURN"},
		{"-d", "8.8.8.8/32", "-j", "RETURN"},
		{"-i", "br0", "-p", "tcp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br0", "-p", "udp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br1", "-p", "tcp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br1", "-p", "udp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
	}
	if got := fake4.GetRules("nat", "MT_DNSOR"); !reflect.DeepEqual(got, wantV4) {
		t.Fatalf("v4 MT_DNSOR =\n%v\nwant:\n%v", got, wantV4)
	}

	wantV6 := [][]string{
		{"-d", "fc00::/7", "-j", "RETURN"},
		{"-d", "fe80::/10", "-j", "RETURN"},
		{"-d", "ff00::/8", "-j", "RETURN"},
		{"-d", "2001:4860:4860::/48", "-j", "RETURN"},
		{"-i", "br0", "-p", "tcp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br0", "-p", "udp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br1", "-p", "tcp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
		{"-i", "br1", "-p", "udp", "--dport", "53", "-j", "REDIRECT", "--to-ports", "3553"},
	}
	if got := fake6.GetRules("nat", "MT_DNSOR"); !reflect.DeepEqual(got, wantV6) {
		t.Fatalf("v6 MT_DNSOR =\n%v\nwant:\n%v", got, wantV6)
	}
}

func TestDNSQueuePolicyGuards(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	_ = ipt.RegisterChainPatch("mangle", "POSTROUTING")
	q := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).DNSQueue("DNSQ", 3553)
	if err := q.Enable(); err != nil {
		t.Fatal(err)
	}

	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00}); err != nil {
		t.Fatal(err)
	}
	got := fake.GetRules("mangle", "MT_DNSQ")
	if len(got) != 5 || !reflect.DeepEqual(got[0], []string{"-m", "connmark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("include MT_DNSQ = %v", got)
	}

	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0xffffd01}); err != nil {
		t.Fatal(err)
	}
	got = fake.GetRules("mangle", "MT_DNSQ")
	if len(got) != 5 || !reflect.DeepEqual(got[0], []string{"-m", "connmark", "--mark", "0xffffd01/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("exclude MT_DNSQ = %v", got)
	}

	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("none MT_DNSQ = %v", got)
	}

	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficOff}); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); len(got) != 4 {
		t.Fatalf("off MT_DNSQ len = %d, want 4", len(got))
	}
}

func TestDNSQueueIncludeAcceptsActiveRouteMarks(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	_ = ipt.RegisterChainPatch("mangle", "POSTROUTING")
	q := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).DNSQueue("DNSQ", 3553)
	if err := q.Enable(); err != nil {
		t.Fatal(err)
	}

	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetRouteMarks([]uint32{0x4d61676a, 0x4d616769, 0x4d616769, 0}); err != nil {
		t.Fatal(err)
	}

	wantDispatch := [][]string{
		{"-m", "connmark", "--mark", "0xffffd00/0xfffffff", "-g", "MT_DNSQ_Q"},
		{"-m", "connmark", "--mark", "0x4d616769", "-g", "MT_DNSQ_Q"},
		{"-m", "connmark", "--mark", "0x4d61676a", "-g", "MT_DNSQ_Q"},
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); !reflect.DeepEqual(got, wantDispatch) {
		t.Fatalf("include dispatch MT_DNSQ = %v, want %v", got, wantDispatch)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ_Q"); len(got) != 4 {
		t.Fatalf("MT_DNSQ_Q len = %d, want 4", len(got))
	}

	// Switching to exclude must drop the subchain and keep the flat guard.
	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0xffffd00}); err != nil {
		t.Fatal(err)
	}
	if fake.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Fatal("MT_DNSQ_Q still exists after switching to exclude")
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); len(got) != 5 || !reflect.DeepEqual(got[0], []string{"-m", "connmark", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("exclude MT_DNSQ = %v", got)
	}

	// Re-enabling include re-creates the subchain with stored route marks; Disable cleans both chains.
	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0xffffd00}); err != nil {
		t.Fatal(err)
	}
	if !fake.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Fatal("MT_DNSQ_Q missing after returning to include")
	}
	if err := q.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if fake.ChainExists("mangle", "MT_DNSQ") || fake.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Fatal("MT_DNSQ or MT_DNSQ_Q still exists after Disable")
	}
}

func TestRouterNotifiesRouteMarksOnCommitAndDisable(t *testing.T) {
	kr := newKernelRouter(t)
	nextMark := uint32(0x4d616769)
	kr.Router.newLink = func(name, iface string) routeLink {
		l := &fakeLink{chain: "MT_" + name, mark: nextMark}
		nextMark++
		kr.links[name] = l
		return l
	}

	var observed [][]uint32
	kr.OnMarksChanged(func(marks []uint32) {
		observed = append(observed, marks)
	})

	if _, err := kr.apply(t, RouteSpec{Name: "a", Interface: "wg0"}, RouteSpec{Name: "b", Interface: "wg1"}); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 1 || !reflect.DeepEqual(observed[0], []uint32{0x4d616769, 0x4d61676a}) {
		t.Fatalf("observed after apply = %v, want [[0x4d616769 0x4d61676a]]", observed)
	}
	if err := kr.Disable(); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || len(observed[1]) != 0 {
		t.Fatalf("observed after Disable = %v, want second entry empty", observed)
	}
}
