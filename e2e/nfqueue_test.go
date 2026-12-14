package e2e

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// NFQUEUE interception on real KeeneticOS. These tests need an emulated router with NFQUEUE enabled; they are skipped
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

// routerDNSFromZone makes the router's own port 53 answer from the test zone: ndm hands the port over to Entware
// (opkg dns-override) and a helper DNS server reading the same zone file as the upstream helper takes it.
func routerDNSFromZone(t *testing.T) {
	t.Helper()
	if isKeenetic {
		rci.Batch(t, map[string]any{"parse": "opkg dns-override"})
	} else {
		rt.MustRun(t, "/etc/init.d/dnsmasq stop")
	}
	var p *Process
	t.Cleanup(func() {
		if p != nil && !p.Exited() {
			_ = p.Stop(5 * time.Second)
		}
		if !isKeenetic {
			rt.Run("/etc/init.d/dnsmasq start")
			return
		}
		rci.Batch(t, map[string]any{"parse": "no opkg dns-override"})
		// ndm takes the port back; wait so the next test does not race it.
		WaitFor(t, 15*time.Second, "ndm on port 53", func() bool {
			out, _ := rt.Run("netstat -lnup | grep ':53 '")
			return strings.Contains(out, "ndnproxy")
		})
	})
	// ndm releases the port asynchronously: retry until the helper has bound it.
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
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			d := StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
			name := "nfq-" + network + ".test"
			g := api.CreateGroup(t, Group{Name: "nfq", Interface: wan, Enable: ptr(true),
				Rules: &[]Rule{{Name: "r", Type: "domain", Rule: name, Enable: true}}})
			SetZone(t, ZoneRecord{Name: name, Type: "A", Value: "203.0.113.130"})

			if got := queryNet(t, network, name, "A"); len(got) != 1 || got[0] != "203.0.113.130" {
				t.Fatalf("answer: %v", got)
			}
			waitMembers(t, ipsetName(g.ID, false), "203.0.113.130")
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
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "nfq-any.test", Enable: true}}})
	SetZone(t, ZoneRecord{Name: "nfq-any.test", Type: "A", Value: "203.0.113.135"})
	if got := query(t, "nfq-any.test", "A"); len(got) != 1 || got[0] != "203.0.113.135" {
		t.Fatalf("answer: %v", got)
	}
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.135")
}

// UDP answers are rewritten on the way: AAAA records are dropped (and not routed). PTR answers
// pass as they are: the fake NXDOMAIN is for the proxy only.
func TestNFQueueRewritesAnswers(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "rw", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "nfq-v6.test", Enable: true}}})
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

// The usual Keenetic setup: ndm's own DNS server answers, MagiTrickle only watches.
func TestNFQueueSeesNDMOwnDNS(t *testing.T) {
	requireNFQueue(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "ndm", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "nfq-ndm.test", Enable: true}}})
	staticHost(t, "nfq-ndm.test", "203.0.113.132")

	if got := query(t, "nfq-ndm.test", "A"); len(got) != 1 || got[0] != "203.0.113.132" {
		t.Fatalf("ndm answer: %v", got)
	}
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.132")
}

// ndm rewrites the tables when an interface changes; the netfilter.d hook must bring the queue rules back, or
// interception silently stops.
func TestNFQueueRulesSurviveNDMRewrite(t *testing.T) {
	requireKeenetic(t)
	requireNFQueue(t)
	routerDNSFromZone(t)
	d := StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "rw", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Name: "r", Type: "domain", Rule: "nfq-after.test", Enable: true}}})

	settleNDMAfter(t)
	setInterface(t, wanRCI, false)
	setInterface(t, wanRCI, true)
	WaitFor(t, 30*time.Second, "hook events", func() bool { return len(hookEvents(d)) > 0 })
	WaitFor(t, 10*time.Second, "queue jump", func() bool { return jumpPresent(t, "iptables", "mangle", "POSTROUTING", "MT_DNSQ") })
	if n := jumps(strings.Split(rt.MustRun(t, "iptables -t mangle -S"), "\n"), "POSTROUTING", "MT_DNSQ"); n != 1 {
		t.Errorf("%d jumps to MT_DNSQ after the rewrite", n)
	}

	SetZone(t, ZoneRecord{Name: "nfq-after.test", Type: "A", Value: "203.0.113.133"})
	query(t, "nfq-after.test", "A")
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.133")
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
