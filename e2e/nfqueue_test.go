package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// NFQUEUE interception. These tests need a kernel with NFQUEUE; they are skipped
// otherwise (see README).
//
// In mode nfqueue there is no proxy and no upstream: the client's query is answered by whatever DNS server listens
// on the router's port 53, and the answer is intercepted on its way back to the client.

func requireNFQueue(t *testing.T) {
	t.Helper()
	if !nfqueueSupported {
		t.Skip("NFQUEUE is not enabled on the emulated router")
	}
}

// routerDNSFromZone makes the router's own port 53 answer from the test zone: on OpenWrt dnsmasq is stopped and a
// helper DNS takes port 53; on KeeneticOS ndnproxy stays running and LAN port 53 is redirected to the helper.
func routerDNSFromZone(t *testing.T) {
	t.Helper()
	if isKeenetic {
		const port = "41101"
		p, err := rt.Spawn("helper-dns53", "/opt/tmp/helper dns :"+port+" /opt/tmp/zone.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Stop(5 * time.Second) })
		for _, proto := range []string{"udp", "tcp"} {
			rule := " PREROUTING -i " + lanIface + " -p " + proto + " --dport 53 -j REDIRECT --to-ports " + port
			rt.MustRun(t, "iptables -t nat -I"+rule)
			t.Cleanup(func() { rt.Run("iptables -t nat -D" + rule) })
		}
		time.Sleep(time.Second)
		if p.Exited() {
			t.Fatalf("helper DNS on port %s exited early: %s", port, p.Log.String())
		}
		return
	}
	rt.MustRun(t, "/etc/init.d/dnsmasq stop")
	var p *Process
	t.Cleanup(func() {
		if p != nil && !p.Exited() {
			_ = p.Stop(5 * time.Second)
		}
		rt.Run("/etc/init.d/dnsmasq start")
	})
	WaitFor(t, 15*time.Second, "helper DNS on port 53", func() bool {
		if p != nil && !p.Exited() {
			return true
		}
		var err error
		if p, err = rt.Spawn("helper-dns53", "/opt/tmp/helper dns :53 /opt/tmp/zone.json"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		return !p.Exited()
	})
}

// Answers to LAN clients over UDP and TCP feed the group's ipset, and the hook sees the real client address.
func TestNFQueueLANAnswersAreRouted(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	d := StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	for i, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			name := "nfq-" + network + ".test"
			addr := []string{"203.0.113.130", "203.0.113.139"}[i]
			g := api.CreateGroup(t, Group{Name: "nfq-" + network, Interface: wan, Enable: ptr(true),
				Rules: &[]Rule{{Type: "domain", Rule: name, Enable: true}}})
			SetZone(t, ZoneRecord{Name: name, Type: "A", Value: addr})

			if got := queryNet(t, network, name, "A"); len(got) != 1 || got[0] != addr {
				t.Fatalf("answer: %v", got)
			}
			waitMembers(t, ipsetName(g.ID, false), addr)
			d.WaitLog(`requested record.*clientAddr=192\.168\.1\.\d+:\d+.*name=`+regexp.QuoteMeta(name)+`.*network=`+network, 5*time.Second)
		})
	}
}

// The queue takes answers on every interface but lo, not only on link: clients also sit in guest segments and behind
// VPN servers. Here the LAN bridge is left out of link and its answers must still be routed.
func TestNFQueueCapturesInterfacesOutsideLink(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true, Links: []string{wan}})
	rules := rt.MustRun(t, "iptables -t mangle -S MT_DNSQ")
	if strings.Contains(rules, "-o "+lanIface) || !strings.Contains(rules, "! -o lo") {
		t.Fatalf("queue rules are not for all interfaces but lo:\n%s", rules)
	}

	g := api.CreateGroup(t, Group{Name: "any", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "nfq-any.test", Enable: true}}})
	SetZone(t, ZoneRecord{Name: "nfq-any.test", Type: "A", Value: "203.0.113.135"})
	if got := query(t, "nfq-any.test", "A"); len(got) != 1 || got[0] != "203.0.113.135" {
		t.Fatalf("answer: %v", got)
	}
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.135")
}

// Queries to port 53 redirected to a resolver on another port: its answers reach mangle POSTROUTING with that source
// port. Only this resolver knows the zone, so an answer proves the redirect worked.
func TestNFQueueAnswersOfRedirectedQueries(t *testing.T) {
	requireNFQueue(t)
	const port = "41100"
	p, err := rt.Spawn("helper-dns-redirect", "/opt/tmp/helper dns :"+port+" /opt/tmp/zone.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(5 * time.Second) })
	for _, proto := range []string{"udp", "tcp"} {
		rule := " PREROUTING -i " + lanIface + " -p " + proto + " --dport 53 -j REDIRECT --to-ports " + port
		rt.MustRun(t, "iptables -t nat -I"+rule)
		t.Cleanup(func() { rt.Run("iptables -t nat -D" + rule) })
	}
	WaitFor(t, 10*time.Second, "helper DNS on port "+port, func() bool {
		if p.Exited() {
			t.Fatalf("helper DNS on port %s exited early: %s", port, p.Log.String())
		}
		_, err := rt.Run("dig +time=1 +tries=1 -p " + port + " @127.0.0.1 probe.test A >/dev/null 2>&1")
		return err == nil
	})

	d := StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	for i, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			name := "nfq-redirect-" + network + ".test"
			addr := []string{"203.0.113.140", "203.0.113.141"}[i]
			g := api.CreateGroup(t, Group{Name: "redirect-" + network, Interface: wan, Enable: ptr(true),
				Rules: &[]Rule{{Type: "domain", Rule: name, Enable: true}}})
			SetZone(t, ZoneRecord{Name: name, Type: "A", Value: addr})

			if got := queryNet(t, network, name, "A"); len(got) != 1 || got[0] != addr {
				t.Fatalf("answer: %v", got)
			}
			waitMembers(t, ipsetName(g.ID, false), addr)
			d.WaitLog(`requested record.*name=`+regexp.QuoteMeta(name)+`.*network=`+network, 5*time.Second)
		})
	}
}

// Large multi-record answers over UDP and TCP plus IPv6 AAAA (with disableDropAAAA) must pass intact and populate ipsets.
func TestNFQueueLargeResponseAndIPv6(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true, DisableAAAA: true})

	g := api.CreateGroup(t, Group{Name: "big-nfq", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "namespace", Rule: "big.nfq.test", Enable: true}}})
	var zone []ZoneRecord
	var wantUDP, wantTCP []string
	for i := 1; i <= 12; i++ {
		ipUDP := fmt.Sprintf("203.0.117.%d", i)
		ipTCP := fmt.Sprintf("203.0.118.%d", i)
		zone = append(zone,
			ZoneRecord{Name: "udp.big.nfq.test", Type: "A", Value: ipUDP},
			ZoneRecord{Name: "tcp.big.nfq.test", Type: "A", Value: ipTCP},
		)
		wantUDP = append(wantUDP, ipUDP)
		wantTCP = append(wantTCP, ipTCP)
	}
	zone = append(zone, ZoneRecord{Name: "v6.big.nfq.test", Type: "AAAA", Value: "2001:db8:77::1"})
	SetZone(t, zone...)

	if got := queryNet(t, "udp", "udp.big.nfq.test", "A"); len(got) != len(wantUDP) {
		t.Fatalf("UDP big answer count = %d, want %d: %v", len(got), len(wantUDP), got)
	}
	if got := queryNet(t, "tcp", "tcp.big.nfq.test", "A"); len(got) != len(wantTCP) {
		t.Fatalf("TCP big answer count = %d, want %d: %v", len(got), len(wantTCP), got)
	}
	waitMembers(t, ipsetName(g.ID, false), append(wantUDP, wantTCP...)...)

	if got := query(t, "v6.big.nfq.test", "AAAA"); len(got) != 1 || got[0] != "2001:db8:77::1" {
		t.Fatalf("AAAA answer = %v", got)
	}
	if ipv6Supported {
		waitMembers(t, ipsetName(g.ID, true), "2001:db8:77::1")
	}
}

// UDP answers are rewritten on the way: AAAA records are dropped (and not routed). PTR answers
// pass as they are: the fake NXDOMAIN is for the proxy only.
func TestNFQueueRewritesAnswers(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "rw", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "nfq-v6.test", Enable: true}}})
	SetZone(t,
		ZoneRecord{Name: "nfq-v6.test", Type: "A", Value: "203.0.113.131"},
		ZoneRecord{Name: "nfq-v6.test", Type: "AAAA", Value: "2001:db8::131"})

	if got := query(t, "nfq-v6.test", "AAAA"); len(got) != 0 {
		t.Errorf("AAAA reached the client: %v", got)
	}
	query(t, "nfq-v6.test", "A")
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.131")
	if got := sortedMembers(t, ipsetName(g.ID, true)); len(got) != 0 {
		t.Errorf("dropped AAAA was routed: %v", got)
	}
	if rcode := queryRcode(t, "131.113.0.203.in-addr.arpa", "PTR"); rcode != "NOERROR" {
		t.Errorf("PTR rcode = %s, want the answer of the DNS server (NOERROR)", rcode)
	}
}

// The usual setup: the router's own DNS server answers, MagiTrickle only watches.
func TestNFQueueSeesRouterOwnDNS(t *testing.T) {
	requireNFQueue(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "own", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "nfq-own.test", Enable: true}}})
	staticHost(t, "nfq-own.test", "203.0.113.132")

	if got := query(t, "nfq-own.test", "A"); len(got) != 1 || got[0] != "203.0.113.132" {
		t.Fatalf("router answer: %v", got)
	}
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.132")
}

// A daemon killed without cleanup leaves the queue rules behind; --queue-bypass keeps DNS working, and the next
// start removes them.
func TestNFQueueDNSSurvivesDaemonKill(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	SetZone(t, ZoneRecord{Name: "nfq-kill.test", Type: "A", Value: "203.0.113.134"})
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	rt.MustRun(t, "killall -9 magitrickled")
	WaitFor(t, 5*time.Second, "daemon gone", func() bool { return !running(t) })
	if !jumpPresent(t, "iptables", "mangle", "POSTROUTING", "MT_DNSQ") {
		t.Fatal("queue rules are gone, the test proves nothing")
	}

	r, err := exchange("udp", "nfq-kill.test", "A")
	if err != nil {
		t.Fatalf("DNS broken with nobody on the queue: %v", err)
	}
	if len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "203.0.113.134" {
		t.Errorf("answer: %v", r.Answer)
	}

	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	if n := jumps(strings.Split(rt.MustRun(t, "iptables -t mangle -S"), "\n"), "POSTROUTING", "MT_DNSQ"); n != 1 {
		t.Errorf("%d jumps to MT_DNSQ after the restart", n)
	}
}
