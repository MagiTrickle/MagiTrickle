package e2e

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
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
	settleNDMAfter(t)
	// ndm accepts everything that went through DNAT, which would hide missing rules of MagiTrickle. Its rule can only be
	// deleted by number (the spec does not match).
	const ndmAccept = "-A FORWARD -m conntrack --ctstate DNAT -j ACCEPT"
	for _, bin := range []string{"iptables", "ip6tables"} {
		find := bin + " -S FORWARD | grep -nx -- '" + ndmAccept + "' | cut -d: -f1"
		out, _ := rt.Run(find)
		line, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			continue // not there
		}
		line-- // line 1 of -S is the policy
		rt.MustRun(t, fmt.Sprintf("%s -D FORWARD %d", bin, line))
		t.Cleanup(func() {
			if out, _ := rt.Run(find); strings.TrimSpace(out) == "" {
				rt.Run(fmt.Sprintf("%s -I FORWARD %d -m conntrack --ctstate DNAT -j ACCEPT", bin, line))
			}
		})
	}
	t.Cleanup(func() {
		rt.Run("iptables -D FORWARD -i mtlan0 -o mtdir0 -j ACCEPT; ip6tables -D FORWARD -i mtlan0 -o mtdir0 -j ACCEPT")
		for _, dev := range []string{"mtlan0", "mtvpn0", "mtdir0"} {
			rt.Run("ip link del " + dev)
		}
	})
	for i, name := range []string{"mtlan", "mtvpn", "mtdir"} {
		net4, net6 := "198.18."+string(rune('1'+i)), "2001:db8:"+string(rune('1'+i))+":"
		rt.MustRun(t, strings.NewReplacer("DEV", name, "NET4", net4, "NET6", net6).Replace(
			"ip link add DEV0 type veth peer name DEV1"+
				// The far end is a host, not the router.
				" && echo 0 > /proc/sys/net/ipv4/conf/DEV1/forwarding && echo 1 > /proc/sys/net/ipv6/conf/DEV1/disable_ipv6"+
				" && echo 0 > /proc/sys/net/ipv6/conf/DEV0/accept_dad; echo 0 > /proc/sys/net/ipv6/conf/DEV0/disable_ipv6"+
				" ; ip addr add NET4.1/24 dev DEV0 && ip link set DEV1 up && ip link set DEV0 up && ip -6 addr add NET6:1/64 dev DEV0"+
				" && M=$(cat /sys/class/net/DEV1/address)"+
				" && for a in NET4.2 NET6:2 "+cdnAddr4+" "+cdnAddr6+"; do ip neigh replace $a lladdr $M dev DEV0 nud permanent; done"))
	}
	rt.MustRun(t, "ip route add "+cdnAddr4+"/32 dev mtdir0 && ip -6 route add "+cdnAddr6+"/128 dev mtdir0")
	// ndm forwards only between its own interfaces. The VPN gets no such rule: letting it through is MagiTrickle's job.
	rt.MustRun(t, "iptables -I FORWARD -i mtlan0 -o mtdir0 -j ACCEPT && ip6tables -I FORWARD -i mtlan0 -o mtdir0 -j ACCEPT")
	for _, dev := range []string{"mtvpn1", "mtdir1"} {
		p, err := rt.Spawn("helper-echo-"+dev, "/opt/tmp/helper echo "+dev)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Stop(5 * time.Second) })
	}
	WaitFor(t, 10*time.Second, "direct path", func() bool { return askCDN(cdnAddr4) == answerOf("mtdir1", cdnAddr4) })
	WaitFor(t, 10*time.Second, "direct IPv6 path", func() bool { return askCDN(cdnAddr6) == answerOf("mtdir1", cdnAddr6) })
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

// askCDN sends packets of one connection from the client to addr and returns "<server><-<source it saw> <address the
// answer came from>", one line per change. There are many packets because ndm's fastnat takes over a connection after
// the first ones and leads the rest past iptables.
func askCDN(addr string) string {
	client := "198.18.1.2"
	if strings.Contains(addr, ":") {
		client = "2001:db8:1::2"
	}
	out, err := rt.Run("/opt/tmp/helper ask mtlan1 mtlan0 " + client + " " + addr + " 50")
	if err != nil {
		return strings.TrimSpace("no answer " + out)
	}
	return strings.TrimSpace(out)
}

func expectPath(t *testing.T, what, addr, server string) {
	t.Helper()
	if got := askCDN(addr); got != answerOf(server, addr) {
		t.Errorf("%s via %s: got %q, want an answer of %s\n%s\n%s", what, addr, got, server,
			strings.Join(snapshot(t).nat4, "\n"), strings.Join(snapshot(t).filter4, "\n"))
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
		Rules: &[]Rule{{Name: "r", Type: ruleType, Rule: rule, Enable: true}}})
}

func TestFakeIPSeparatesDomainsOnOneAddress(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t,
		ZoneRecord{Name: "vpn.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "direct.test", Type: "CNAME", Value: "cdn.test"},
		ZoneRecord{Name: "cdn.test", Type: "A", Value: cdnAddr4},
		ZoneRecord{Name: "cdn.test", Type: "AAAA", Value: cdnAddr6})

	for _, mode := range []string{"all", "routed"} {
		for _, qtype := range []string{"A", "AAAA"} {
			t.Run(mode+"/"+qtype, func(t *testing.T) {
				StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true, FakeIP: "{enabled: true, mode: " + mode + "}"})
				vpnGroup(t, "vpn", "domain", "vpn.test")

				vpn, direct := one(t, "vpn.test", qtype), one(t, "direct.test", qtype)
				if !isFake(vpn) || isFake(direct) != (mode == "all") || vpn == direct {
					t.Fatalf("vpn.test %s, direct.test %s", vpn, direct)
				}
				expectPath(t, "vpn.test", vpn, "mtvpn1")
				expectPath(t, "direct.test", direct, "mtdir1")

				if mode == "all" {
					// The client does not ask again: the rule must reach the address it already has.
					vpnGroup(t, "later", "domain", "direct.test")
					expectPath(t, "direct.test after adding a rule", direct, "mtvpn1")
				}
			})
		}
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
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "many.test", Enable: true}}})

	addr := one(t, "many.test", "A")
	if !strings.HasPrefix(addr, "10.200.0.") {
		t.Errorf("%s is not from the configured pool", addr)
	}
	waitMembers(t, ipsetName(g.ID, false), addr)
	if rules := snapshot(t).nat4; count(rules, "-j DNAT --to-destination 203.0.113.") != 1 ||
		!containsLine(rules, "-d "+addr+"/32 -j DNAT --to-destination 203.0.113.201") {
		t.Errorf("translations: %v", rules)
	}
	if got := query(t, "other.test", "A"); len(got) != 2 {
		t.Errorf("answer outside the rules was cut: %v", got)
	}
}

func fakeJumps(t *testing.T) int {
	t.Helper()
	return count(snapshot(t).nat4, "-d "+fakePool4+" -j MT_FAKEIP")
}

// ndm rewrites the nat table on its own; translations already given to clients must come back with it.
func TestFakeIPSurvivesNDMRewrite(t *testing.T) {
	requireKeenetic(t)
	fakeIPNetwork(t)
	SetZone(t, ZoneRecord{Name: "rewrite.test", Type: "A", Value: cdnAddr4})
	d := StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
	vpnGroup(t, "rewrite", "domain", "rewrite.test")
	addr := one(t, "rewrite.test", "A")
	expectPath(t, "before", addr, "mtvpn1")

	rt.MustRun(t, "iptables -t nat -F PREROUTING && iptables -t nat -F MT_FAKEIP")
	runHook(t, "iptables", "nat")
	WaitFor(t, 10*time.Second, "translation", func() bool { return askCDN(addr) == answerOf("mtvpn1", addr) })

	before := len(hookEvents(d))
	setInterface(t, wanRCI, false)
	setInterface(t, wanRCI, true)
	WaitFor(t, 30*time.Second, "hook events", func() bool { return len(hookEvents(d)) > before })
	WaitFor(t, 20*time.Second, "translation after ndm", func() bool { return fakeJumps(t) == 2 && askCDN(addr) == answerOf("mtvpn1", addr) })
}

func TestFakeIPCleanup(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t, ZoneRecord{Name: "clean.test", Type: "A", Value: cdnAddr4})
	cfg := DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"}
	d := StartDaemon(t, cfg)
	vpnGroup(t, "clean", "domain", "clean.test")
	addr := one(t, "clean.test", "A")
	if n := fakeJumps(t); n != 2 {
		t.Fatalf("%d jumps to MT_FAKEIP, want PREROUTING and OUTPUT", n)
	}
	if s := snapshot(t); !strings.Contains(s.rules4, "iif mtvpn0") || !strings.Contains(s.rules6, "iif mtvpn0") {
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
	if n := count(snapshot(t).nat4, "-j DNAT --to-destination 203.0.113."); n != 2 {
		t.Fatalf("%d translations", n)
	}
	WaitFor(t, 2*time.Minute, "expiry", func() bool { return !containsLine(snapshot(t).nat4, "203.0.113.210") })
	if !containsLine(snapshot(t).nat4, "-d "+long+"/32 -j DNAT --to-destination 203.0.113.211") {
		t.Error("live translation removed")
	}
}

// The same over NFQUEUE, where the answer is rewritten in flight.
func TestFakeIPNFQueue(t *testing.T) {
	requireNFQueue(t)
	fakeIPNetwork(t)
	routerDNSFromZone(t)
	SetZone(t, ZoneRecord{Name: "nfq-fake.test", Type: "A", Value: cdnAddr4},
		ZoneRecord{Name: "nfq-plain.test", Type: "A", Value: cdnAddr4})
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
	vpnGroup(t, "nfq", "domain", "nfq-fake.test")
	fake := one(t, "nfq-fake.test", "A")
	if !isFake(fake) {
		t.Fatalf("answer: %s", fake)
	}
	expectPath(t, "nfq-fake.test", fake, "mtvpn1")
	expectPath(t, "nfq-plain.test", one(t, "nfq-plain.test", "A"), "mtdir1")
}

// With disableRemap53 the router's own DNS server asks MagiTrickle, so the router itself gets fake addresses too.
func TestFakeIPWorksForRouterItself(t *testing.T) {
	SetZone(t, ZoneRecord{Name: "self.test", Type: "A", Value: "192.168.1.1"})
	StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
	api.CreateGroup(t, Group{Name: "self", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "self.test", Enable: true}}})
	addr := one(t, "self.test", "A")
	if !isFake(addr) {
		t.Fatalf("answer: %s", addr)
	}
	// The WAN is offline: stand in for the default route a real router has.
	rt.MustRun(t, "ip route add "+fakePool4+" dev "+wan)
	t.Cleanup(func() { rt.Run("ip route del " + fakePool4 + " dev " + wan) })
	if out, err := rt.Run("ping -c 1 -W 3 " + addr); err != nil {
		t.Errorf("%s is not translated for the router: %v\n%s", addr, err, out)
	}
}
