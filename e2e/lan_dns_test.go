package e2e

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// A query to port 53 from a LAN client is redirected to MagiTrickle, which feeds the group's ipset.
func TestLANClientDNSIsRedirectedToProxy(t *testing.T) {
	d := UseDaemon(t, DaemonConfig{ShowAll: true})
	WaitFor(t, 5*time.Second, "DNSOR", func() bool { return jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR") })
	for i, network := range []string{"tcp", "udp"} {
		t.Run(network, func(t *testing.T) {
			name := "lan-" + network + ".test"
			addr := []string{"203.0.113.120", "203.0.113.123"}[i]
			g := api.CreateGroup(t, Group{Name: "lan-" + network, Interface: wan, Enable: ptr(true),
				Rules: &[]Rule{{Type: "domain", Rule: name, Enable: true}}})
			SetZone(t, ZoneRecord{Name: name, Type: "A", Value: addr})

			r, err := exchange(network, name, "A")
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != addr {
				t.Fatalf("answer: %v", r.Answer)
			}
			waitMembers(t, ipsetName(g.ID, false), addr)
			// The client address the proxy saw is the emulated LAN host, not loopback: the packet really
			// went through nat PREROUTING.
			d.WaitLog(`requested record.*clientAddr=192\.168\.1\.\d+:\d+.*name=`+regexp.QuoteMeta(name), 5*time.Second)
		})
	}
}

// Without the redirect the query goes to the system resolver and MagiTrickle never sees it.
func TestLANClientDNSBypassesProxyWithoutRemap(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{ShowAll: true, DisableRemap53: true})
	SetZone(t, ZoneRecord{Name: "noremap.test", Type: "A", Value: "203.0.113.121"})
	c := &dns.Client{Net: "udp", Timeout: 5 * time.Second}
	m := new(dns.Msg)
	m.SetQuestion("noremap.test.", dns.TypeA)
	_, _, _ = c.Exchange(m, "127.0.0.1:8053") // answer comes from dnsmasq (or times out); either way not from us
	time.Sleep(time.Second)
	if d.CountLog(`requested record.*noremap\.test`) != 0 {
		t.Error("the proxy saw a query although disableRemap53 is set")
	}
}

// Stopping the daemon removes the redirect, so the LAN keeps resolving through dnsmasq.
func TestLANClientDNSWorksAfterDaemonStops(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{ShowAll: true})
	WaitFor(t, 5*time.Second, "DNSOR", func() bool { return jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR") })
	staticHost(t, "router-own.test", "203.0.113.122")
	if err := d.Stop(15 * time.Second); err != nil {
		t.Fatal(err)
	}
	r, err := exchange("tcp", "router-own.test", "A")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Errorf("dnsmasq did not answer after the daemon stopped: %v", r.Answer)
	}
}

// An IPv6 LAN client querying port 53 must be redirected through ip6tables nat MT_DNSOR to MagiTrickle's proxy
// and populate the group's IPv6 ipset.
func TestIPv6LANDNSRedirectedToProxy(t *testing.T) {
	requireIPv6(t)
	if !vethSupported || !netnsSupported {
		t.Skip("veth / ip netns is not supported by the emulated router kernel")
	}
	settleAfter(t)

	const (
		ns     = "mtv6lan"
		dev0   = "mtv6lan0"
		dev1   = "mtv6lan1"
		rtrIP  = "2001:db8:99::1"
		cliIP  = "2001:db8:99::2"
		domain = "v6lan.dns.test"
		addr6  = "2001:db8:99::77"
	)
	rt.Run("ip netns del " + ns + "; ip link del " + dev0)
	rt.MustRun(t, "ip netns add "+ns+
		" && ip link add "+dev0+" type veth peer name "+dev1+" netns "+ns+
		" && echo 0 > /proc/sys/net/ipv6/conf/"+dev0+"/accept_dad"+
		" && echo 0 > /proc/sys/net/ipv6/conf/"+dev0+"/disable_ipv6"+
		" && ip -6 addr add "+rtrIP+"/64 dev "+dev0+" && ip link set "+dev0+" up"+
		" && ip -n "+ns+" link set lo up"+
		" && ip netns exec "+ns+" sh -c 'echo 0 > /proc/sys/net/ipv6/conf/"+dev1+"/accept_dad; echo 0 > /proc/sys/net/ipv6/conf/"+dev1+"/disable_ipv6'"+
		" && ip -n "+ns+" -6 addr add "+cliIP+"/64 dev "+dev1+" && ip -n "+ns+" link set "+dev1+" up"+
		" && ip -n "+ns+" -6 route replace default via "+rtrIP+" dev "+dev1)
	t.Cleanup(func() { rt.Run("ip link del " + dev0 + "; ip netns del " + ns) })

	d := StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true, Links: []string{lanIface, dev0}})
	g := api.CreateGroup(t, Group{
		Name: "v6lan", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: domain, Enable: true}},
	})
	SetZone(t, ZoneRecord{Name: domain, Type: "AAAA", Value: addr6})

	WaitFor(t, 10*time.Second, "ip6tables MT_DNSOR redirect for "+rtrIP, func() bool {
		return containsLine(mtRules(t, "nat", true), rtrIP)
	})

	out := strings.TrimSpace(rt.MustRun(t, "ip netns exec "+ns+" dig +short +time=3 +tries=2 @"+rtrIP+" "+domain+" AAAA"))
	if out != addr6 {
		t.Fatalf("IPv6 LAN dig @%s = %q, want %s", rtrIP, out, addr6)
	}
	waitMembers(t, ipsetName(g.ID, true), addr6)
	d.WaitLog(`requested record.*clientAddr=\[`+regexp.QuoteMeta(cliIP)+`\]:\d+.*name=`+regexp.QuoteMeta(domain), 5*time.Second)
}
