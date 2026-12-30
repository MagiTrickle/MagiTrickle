package e2e

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// Fake IP: domains that share one real address get addresses of their own, so routing one of them does not affect
// the others. The traffic itself is checked, not only the rules: "hosts" on veth pairs send raw frames (helper/peer.go).

const (
	fakePool4 = "198.19.0.0/16"
	fakePool6 = "2001:2::/112"
	// cdnAddr4 and cdnAddr6 are reachable both through the VPN and directly; the answer tells which way was taken.
	cdnAddr4 = "203.0.113.200"
	cdnAddr6 = "2001:db8:200::1"
)

func isFake(addr string) bool {
	ip, err := netip.ParseAddr(addr)
	return err == nil && (netip.MustParsePrefix(fakePool4).Contains(ip) || netip.MustParsePrefix(fakePool6).Contains(ip))
}

// fakeIPNetwork connects to the router a client (mtlan) and the CDN server twice: behind the "VPN" (mtvpn, reached
// only through a group) and behind the default path (mtdir, in the main routing table).
func fakeIPNetwork(t *testing.T) {
	t.Helper()
	requireVeth(t)
	settleAfter(t)
	t.Cleanup(func() {
		rt.Run("iptables -D FORWARD -i mtlan0 -o mtdir0 -j ACCEPT; ip6tables -D FORWARD -i mtlan0 -o mtdir0 -j ACCEPT 2>/dev/null")
		for _, dev := range []string{"mtlan0", "mtvpn0", "mtdir0"} {
			rt.Run("ip link del " + dev)
		}
	})
	for i, name := range []string{"mtlan", "mtvpn", "mtdir"} {
		net4, net6 := "198.18."+string(rune('1'+i)), "2001:db8:"+string(rune('1'+i))+":"
		cmd := "ip link add DEV0 type veth peer name DEV1" +
			// The far end is a host, not the router.
			" && echo 0 > /proc/sys/net/ipv4/conf/DEV1/forwarding" +
			" && ip addr add NET4.1/24 dev DEV0 && ip link set DEV1 up && ip link set DEV0 up" +
			" && M=$(cat /sys/class/net/DEV1/address)" +
			" && for a in NET4.2 " + cdnAddr4 + "; do ip neigh replace $a lladdr $M dev DEV0 nud permanent; done"
		if ipv6Supported {
			cmd += " && echo 1 > /proc/sys/net/ipv6/conf/DEV1/disable_ipv6" +
				" && echo 0 > /proc/sys/net/ipv6/conf/DEV0/accept_dad; echo 0 > /proc/sys/net/ipv6/conf/DEV0/disable_ipv6" +
				" ; ip -6 addr add NET6:1/64 dev DEV0" +
				" && for a in NET6:2 " + cdnAddr6 + "; do ip neigh replace $a lladdr $M dev DEV0 nud permanent; done"
		}
		rt.MustRun(t, strings.NewReplacer("DEV", name, "NET4", net4, "NET6", net6).Replace(cmd))
	}
	rt.MustRun(t, "ip route add "+cdnAddr4+"/32 dev mtdir0")
	// The VPN gets no such rule: letting it through is MagiTrickle's job.
	rt.MustRun(t, "iptables -I FORWARD -i mtlan0 -o mtdir0 -j ACCEPT")
	if ipv6Supported {
		rt.MustRun(t, "ip -6 route add "+cdnAddr6+"/128 dev mtdir0 && ip6tables -I FORWARD -i mtlan0 -o mtdir0 -j ACCEPT")
	}
	for _, dev := range []string{"mtvpn1", "mtdir1"} {
		p, err := rt.Spawn("helper-echo-"+dev, "/opt/tmp/helper echo "+dev)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Stop(5 * time.Second) })
	}
	WaitFor(t, 10*time.Second, "direct path", func() bool { return askCDN(cdnAddr4) == answerOf("mtdir1", cdnAddr4) })
	if ipv6Supported {
		WaitFor(t, 10*time.Second, "direct IPv6 path", func() bool { return askCDN(cdnAddr6) == answerOf("mtdir1", cdnAddr6) })
	}
}

// answerOf is what askCDN returns when server answered from addr. The VPN side must see the router's address
// (masquerade), the direct one sees the client's.
func answerOf(server, addr string) string {
	seen := map[string][2]string{"mtvpn1": {"198.18.2.1", "2001:db8:2::1"}, "mtdir1": {"198.18.1.2", "2001:db8:1::2"}}[server]
	if strings.Contains(addr, ":") {
		return server + "<-" + seen[1] + " " + addr
	}
	return server + "<-" + seen[0] + " " + addr
}

var nextAskPort = func() *atomic.Uint32 {
	var p atomic.Uint32
	p.Store(rand.Uint32N(40000))
	return &p
}()

// askPeer sends packets of one connection from the client to addr with a unique source port so an existing conntrack
// entry from an earlier probe cannot mask current NAT/routing rules, and returns "<server><-<source it saw> <address
// the answer came from>", one line per change.
func askPeer(addr string, dscp int) string {
	client := "198.18.1.2"
	if strings.Contains(addr, ":") {
		client = "2001:db8:1::2"
	}
	port := 20000 + nextAskPort.Add(1)%40000
	out, err := rt.Run(fmt.Sprintf("/opt/tmp/helper ask mtlan1 mtlan0 %s %s 15 %d %d", client, addr, dscp, port))
	if err != nil {
		return strings.TrimSpace("no answer " + out)
	}
	return strings.TrimSpace(out)
}

func askCDN(addr string) string { return askPeer(addr, 0) }

func expectPath(t *testing.T, what, addr, server string) {
	t.Helper()
	if got := askCDN(addr); got != answerOf(server, addr) {
		ipv6 := strings.Contains(addr, ":")
		t.Errorf("%s via %s: got %q, want an answer of %s\n%s\n%s", what, addr, got, server,
			strings.Join(mtRules(t, "nat", ipv6), "\n"), strings.Join(mtRules(t, "filter", ipv6), "\n"))
	}
}

func one(t *testing.T, name, qtype string) string {
	t.Helper()
	got := addresses(query(t, name, qtype))
	if len(got) != 1 {
		t.Fatalf("%s %s: %v", name, qtype, got)
	}
	return got[0]
}

// addresses drops CNAME targets from the answer.
func addresses(answers []string) []string {
	var out []string
	for _, a := range answers {
		if _, err := netip.ParseAddr(a); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func vpnGroup(t *testing.T, name, ruleType, rule string) Group {
	t.Helper()
	return api.CreateGroup(t, Group{Name: name, Interface: "mtvpn0", Enable: ptr(true),
		Rules: &[]Rule{{Type: ruleType, Rule: rule, Enable: true}}})
}

func TestFakeIPSeparatesDomainsOnOneAddress(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t,
		ZoneRecord{Name: "vpn4.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "direct4.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "vpn6.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "direct6.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "cdn.test", Type: "A", Value: cdnAddr4},
		ZoneRecord{Name: "cdn.test", Type: "AAAA", Value: cdnAddr6})

	cases := []struct{ qtype, vpnName, directName string }{
		{"A", "vpn4.test", "direct4.test"},
	}
	if ipv6Supported {
		cases = append(cases, struct{ qtype, vpnName, directName string }{"AAAA", "vpn6.test", "direct6.test"})
	}
	for _, mode := range []string{"all", "routed"} {
		t.Run(mode, func(t *testing.T) {
			StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true, FakeIP: "{enabled: true, mode: " + mode + "}"})
			for _, tc := range cases {
				t.Run(tc.qtype, func(t *testing.T) {
					vpnGroup(t, "vpn-"+tc.qtype, "domain", tc.vpnName)

					vpn, direct := one(t, tc.vpnName, tc.qtype), one(t, tc.directName, tc.qtype)
					if !isFake(vpn) || isFake(direct) != (mode == "all") || vpn == direct {
						t.Fatalf("%s %s, %s %s", tc.vpnName, vpn, tc.directName, direct)
					}
					expectPath(t, tc.vpnName, vpn, "mtvpn1")
					expectPath(t, tc.directName, direct, "mtdir1")

					if mode == "all" {
						// The client does not ask again: the rule must reach the address it already has.
						vpnGroup(t, "later-"+tc.qtype, "domain", tc.directName)
						expectPath(t, tc.directName+" after adding a rule", direct, "mtvpn1")
					}
				})
			}
		})
	}
}

// Subnet rules are written for real addresses, which packets of the client no longer carry.
func TestFakeIPFollowsSubnetRules(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t, ZoneRecord{Name: "subnet.test", Type: "A", Value: cdnAddr4})
	StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: all}"})
	addr := one(t, "subnet.test", "A")
	expectPath(t, "before the rule", addr, "mtdir1")
	vpnGroup(t, "subnet", "subnet", "203.0.113.0/24")
	expectPath(t, "fake address", addr, "mtvpn1")
	expectPath(t, "real address", cdnAddr4, "mtvpn1")
}

func TestFakeIPMaxAddresses(t *testing.T) {
	SetZone(t,
		ZoneRecord{Name: "many.test", Type: "A", Value: "203.0.113.201"},
		ZoneRecord{Name: "many.test", Type: "A", Value: "203.0.113.202"},
		ZoneRecord{Name: "many.test", Type: "A", Value: "203.0.113.203"},
		ZoneRecord{Name: "other.test", Type: "A", Value: "203.0.113.201"},
		ZoneRecord{Name: "other.test", Type: "A", Value: "203.0.113.202"})
	StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed, maxAddresses: 1, pool: [10.200.0.0/24]}"})
	g := api.CreateGroup(t, Group{Name: "first", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "many.test", Enable: true}}})

	addr := one(t, "many.test", "A")
	if !strings.HasPrefix(addr, "10.200.0.") {
		t.Errorf("%s is not from the configured pool", addr)
	}
	waitMembers(t, ipsetName(g.ID, false), addr)
	if rules := mtRules(t, "nat", false); count(rules, "-j DNAT --to-destination 203.0.113.") != 1 ||
		!containsLine(rules, "-d "+addr+"/32 -j DNAT --to-destination 203.0.113.201") {
		t.Errorf("translations: %v", rules)
	}
	if got := query(t, "other.test", "A"); len(got) != 2 {
		t.Errorf("answer outside the rules was cut: %v", got)
	}
}

func fakeJumps(t *testing.T) int {
	t.Helper()
	return count(mtRules(t, "nat", false), "-d "+fakePool4+" -j MT_FAKEIP")
}

func TestFakeIPCleanup(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t, ZoneRecord{Name: "clean.test", Type: "A", Value: cdnAddr4})
	cfg := DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"}
	d := StartDaemon(t, cfg)
	vpnGroup(t, "clean", "domain", "clean.test")
	addr := one(t, "clean.test", "A")
	if !isFake(addr) {
		t.Fatalf("expected fake address, got %s", addr)
	}
	if n := fakeJumps(t); n != 2 {
		t.Fatalf("%d jumps to MT_FAKEIP, want PREROUTING and OUTPUT", n)
	}
	if s := snapshot(t); !strings.Contains(s.rules4, "iif mtvpn0") || (ipv6Supported && !strings.Contains(s.rules6, "iif mtvpn0")) {
		t.Errorf("no rules for replies:\n%s", s)
	}
	if err := d.Stop(15 * time.Second); err != nil {
		t.Fatal(err)
	}
	if s := snapshot(t); !s.empty() {
		t.Errorf("left after stop:\n%s", s)
	}

	StartDaemon(t, cfg)
	vpnGroup(t, "clean", "domain", "clean.test")
	addr = one(t, "clean.test", "A")
	rt.MustRun(t, "killall -9 magitrickled")
	WaitFor(t, 5*time.Second, "daemon gone", func() bool { return !running(t) })
	expectPath(t, "with the daemon killed", addr, "mtvpn1")

	// Disabled (the default): the leftovers go away and answers are untouched.
	StartDaemon(t, DaemonConfig{ShowAll: true})
	if s := snapshot(t); containsLine(s.nat4, "MT_FAKEIP") || strings.Contains(s.rules4+s.rules6, "iif") {
		t.Errorf("left after a kill:\n%s", s)
	}
	vpnGroup(t, "clean", "domain", "clean.test")
	if got := one(t, "clean.test", "A"); got != cdnAddr4 {
		t.Errorf("answer with fake IP disabled: %s", got)
	}
	expectPath(t, "real address", cdnAddr4, "mtvpn1")
}

// Expired translations are removed, and the ones still in use stay. Takes over a minute (the grace period).
func TestFakeIPExpiry(t *testing.T) {
	SetZone(t, ZoneRecord{Name: "short.test", Type: "A", Value: "203.0.113.210", TTL: 1},
		ZoneRecord{Name: "long.test", Type: "A", Value: "203.0.113.211", TTL: 600})
	StartDaemon(t, DaemonConfig{ShowAll: true, AdditionalTTL: "1s", FakeIP: "{enabled: true, mode: all}"})
	one(t, "short.test", "A")
	long := one(t, "long.test", "A")
	if n := count(mtRules(t, "nat", false), "-j DNAT --to-destination 203.0.113."); n != 2 {
		t.Fatalf("%d translations", n)
	}
	WaitFor(t, 2*time.Minute, "expiry", func() bool { return !containsLine(mtRules(t, "nat", false), "203.0.113.210") })
	if !containsLine(mtRules(t, "nat", false), "-d "+long+"/32 -j DNAT --to-destination 203.0.113.211") {
		t.Error("live translation removed")
	}
}

func assertHTTPSHints(t *testing.T, name string, wantHints bool) {
	t.Helper()
	r, err := exchange("udp", name, "HTTPS")
	if err != nil {
		t.Fatalf("HTTPS query %s: %v", name, err)
	}
	var found *dns.HTTPS
	for _, rr := range r.Answer {
		if h, ok := rr.(*dns.HTTPS); ok {
			found = h
			break
		}
	}
	if found == nil {
		t.Fatalf("no HTTPS record in answer for %s: %v", name, r.Answer)
	}
	hasALPN, hasHint := false, false
	for _, kv := range found.Value {
		switch kv.(type) {
		case *dns.SVCBAlpn:
			hasALPN = true
		case *dns.SVCBIPv4Hint, *dns.SVCBIPv6Hint:
			hasHint = true
		}
	}
	if !hasALPN {
		t.Errorf("%s: alpn parameter lost in HTTPS RR: %v", name, found)
	}
	if hasHint != wantHints {
		t.Errorf("%s: HTTPS address hints present = %v, want %v (%v)", name, hasHint, wantHints, found)
	}
}

// HTTPS/SVCB records carrying ipv4hint/ipv6hint must have those hints stripped for FakeIP-eligible domains
// so browsers cannot bypass FakeIP translation, while non-eligible domains keep their hints intact.
func TestFakeIPStripsHTTPSAddrHints(t *testing.T) {
	SetZone(t,
		ZoneRecord{Name: "https.fake.test", Type: "HTTPS", Value: "1 . alpn=h2 ipv4hint=203.0.113.200 ipv6hint=2001:db8:200::1"},
		ZoneRecord{Name: "plain.fake.test", Type: "HTTPS", Value: "1 . alpn=h2 ipv4hint=203.0.113.200 ipv6hint=2001:db8:200::1"},
	)
	StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true, FakeIP: "{enabled: true, mode: routed}"})
	api.CreateGroup(t, Group{Name: "https", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "https.fake.test", Enable: true}}})

	assertHTTPSHints(t, "https.fake.test", false)
	assertHTTPSHints(t, "plain.fake.test", true)
}

// The same over NFQUEUE, where the answer is rewritten in flight.
func TestFakeIPNFQueue(t *testing.T) {
	requireNFQueue(t)
	fakeIPNetwork(t)
	routerDNSFromZone(t)
	SetZone(t,
		ZoneRecord{Name: "nfq-fake.test", Type: "A", Value: cdnAddr4},
		ZoneRecord{Name: "nfq-plain.test", Type: "A", Value: cdnAddr4},
		ZoneRecord{Name: "nfq-fake.test", Type: "AAAA", Value: cdnAddr6},
		ZoneRecord{Name: "nfq-plain.test", Type: "AAAA", Value: cdnAddr6},
		ZoneRecord{Name: "nfq-fake.test", Type: "HTTPS", Value: "1 . alpn=h2 ipv4hint=" + cdnAddr4},
		ZoneRecord{Name: "nfq-plain.test", Type: "HTTPS", Value: "1 . alpn=h2 ipv4hint=" + cdnAddr4},
	)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true, DisableAAAA: true, FakeIP: "{enabled: true, mode: routed}"})
	vpnGroup(t, "nfq", "domain", "nfq-fake.test")
	fake := one(t, "nfq-fake.test", "A")
	if !isFake(fake) {
		t.Fatalf("answer: %s", fake)
	}
	expectPath(t, "nfq-fake.test", fake, "mtvpn1")
	expectPath(t, "nfq-plain.test", one(t, "nfq-plain.test", "A"), "mtdir1")
	if ipv6Supported {
		fake6 := one(t, "nfq-fake.test", "AAAA")
		if !isFake(fake6) {
			t.Fatalf("AAAA answer: %s", fake6)
		}
		expectPath(t, "nfq-fake.test AAAA", fake6, "mtvpn1")
		expectPath(t, "nfq-plain.test AAAA", one(t, "nfq-plain.test", "AAAA"), "mtdir1")
	}
	assertHTTPSHints(t, "nfq-fake.test", false)
	assertHTTPSHints(t, "nfq-plain.test", true)
}

// With disableRemap53 the router's own DNS server asks MagiTrickle on port 3553, so the router itself gets fake addresses too.
func TestFakeIPWorksForRouterItself(t *testing.T) {
	SetZone(t, ZoneRecord{Name: "self.test", Type: "A", Value: "192.168.1.1"})
	StartDaemon(t, DaemonConfig{ShowAll: true, DisableRemap53: true, FakeIP: "{enabled: true, mode: routed}"})
	api.CreateGroup(t, Group{Name: "self", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "self.test", Enable: true}}})
	addr := strings.TrimSpace(rt.MustRun(t, "dig +short +time=3 +tries=1 -p 3553 @127.0.0.1 self.test A"))
	if !isFake(addr) {
		t.Fatalf("answer from local port 3553: %q", addr)
	}
	// The WAN is offline: stand in for the default route a real router has.
	rt.MustRun(t, "ip route add "+fakePool4+" dev "+wan)
	t.Cleanup(func() { rt.Run("ip route del " + fakePool4 + " dev " + wan) })
	if out, err := rt.Run("ping -c 1 -W 3 " + addr); err != nil {
		t.Errorf("%s is not translated for the router: %v\n%s", addr, err, out)
	}
}

// Exhausting a tiny FakeIP pool falls back cleanly to real addresses without crashing, and FakeIP coexists with DSCP routing.
func TestFakeIPPoolExhaustionAndDSCPCoexistence(t *testing.T) {
	t.Run("tiny pool exhaustion falls back to real IP", func(t *testing.T) {
		SetZone(t,
			ZoneRecord{Name: "p1.pool.test", Type: "A", Value: "203.0.113.231"},
			ZoneRecord{Name: "p2.pool.test", Type: "A", Value: "203.0.113.232"},
			ZoneRecord{Name: "p3.pool.test", Type: "A", Value: "203.0.113.233"},
		)
		// /31 holds 2 addresses (.0 and .1); the 3rd domain exhausts the pool and must fall back to its real IP.
		d := StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: all, pool: [10.201.0.0/31]}"})
		a1 := one(t, "p1.pool.test", "A")
		a2 := one(t, "p2.pool.test", "A")
		if !strings.HasPrefix(a1, "10.201.0.") || !strings.HasPrefix(a2, "10.201.0.") || a1 == a2 {
			t.Fatalf("first two fake IPs = (%s, %s), want distinct addresses in 10.201.0.0/31", a1, a2)
		}
		if a3 := one(t, "p3.pool.test", "A"); a3 != "203.0.113.233" {
			t.Errorf("exhausted pool answer = %s, want real fallback 203.0.113.233", a3)
		}
		d.WaitLog(`fake IP pool is exhausted`, 5*time.Second)
		if d.Exited() {
			t.Fatal("daemon died on pool exhaustion")
		}
		rules := mtRules(t, "nat", false)
		if n := count(rules, "-j DNAT --to-destination 203.0.113."); n != 2 {
			t.Errorf("DNAT count = %d, want 2:\n%s", n, strings.Join(rules, "\n"))
		}
	})

	t.Run("coexists with DSCP", func(t *testing.T) {
		fakeIPNetwork(t)
		SetZone(t, ZoneRecord{Name: "combo.fake.test", Type: "A", Value: cdnAddr4})
		StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
		vpnGroup(t, "combo-fake", "domain", "combo.fake.test")
		api.CreateGroup(t, Group{
			Name: "combo-dscp", Interface: "mtvpn0", Enable: ptr(true),
			Rules: &[]Rule{{Type: "dscp", Rule: "26", Enable: true}},
		})
		WaitFor(t, 5*time.Second, "DSCP rule", func() bool {
			return containsLine(mtRules(t, "mangle", false), "--dscp")
		})

		fake := one(t, "combo.fake.test", "A")
		if !isFake(fake) {
			t.Fatalf("expected fake IP, got %s", fake)
		}
		expectPath(t, "FakeIP domain", fake, "mtvpn1")
		expectDSCPPath(t, "DSCP 26 direct target", cdnAddr4, 26, "mtvpn1")
		expectDSCPPath(t, "unmarked direct target", cdnAddr4, 0, "mtdir1")
	})
}
