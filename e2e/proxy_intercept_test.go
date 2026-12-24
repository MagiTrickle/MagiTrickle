package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const proxyDNSPath = "/system/dns/proxy"

type proxySettings struct {
	InterceptAll     bool     `json:"interceptAll"`
	InterceptExclude []string `json:"interceptExclude"`
}
type proxyStatus struct {
	Settings proxySettings `json:"settings"`
	Revision string        `json:"revision"`
	Runtime  struct {
		Mode string `json:"mode"`
	} `json:"runtime"`
}

func readProxySettings(t *testing.T) proxyStatus {
	t.Helper()
	var status proxyStatus
	api.OK(t, "GET", proxyDNSPath, nil, &status)
	return status
}
func setProxySettings(t *testing.T, all bool, excluded ...string) proxyStatus {
	t.Helper()
	current := readProxySettings(t)
	var updated proxyStatus
	api.OK(t, "PUT", proxyDNSPath, map[string]any{"revision": current.Revision, "settings": proxySettings{all, append([]string{}, excluded...)}}, &updated)
	return updated
}

// Three offline namespaces model two client segments and an external resolver.
// Their requests must cross the installed daemon's real routing and NAT hooks.
func proxyDNSNetwork(t *testing.T) {
	t.Helper()
	settleAfter(t)
	for i, name := range []string{"mtdnsc", "mtdnsr", "mtdnso"} {
		subnet := strconv.Itoa(40 + i)
		ns := name + "ns"
		rt.Run("ip netns del " + ns)
		rt.MustRun(t, "ip netns add "+ns+" && ip link add "+name+"0 type veth peer name "+name+"1 netns "+ns+
			" && ip addr add 198.18."+subnet+".1/24 dev "+name+"0 && ip link set "+name+"0 up"+
			" && ip -6 addr add 2001:db8:"+subnet+"::1/64 dev "+name+"0 nodad"+
			" && ip -n "+ns+" link set lo up && ip -n "+ns+" link set "+name+"1 up"+
			" && ip -n "+ns+" addr add 198.18."+subnet+".2/24 dev "+name+"1"+
			" && ip -n "+ns+" -6 addr add 2001:db8:"+subnet+"::2/64 dev "+name+"1 nodad"+
			" && ip -n "+ns+" route add default via 198.18."+subnet+".1"+
			" && ip -n "+ns+" -6 route add default via 2001:db8:"+subnet+"::1")
		for _, tool := range []string{"iptables", "ip6tables"} {
			rule := " FORWARD -i " + name + "0 -j ACCEPT"
			rt.MustRun(t, tool+" -I"+rule)
			t.Cleanup(func() { rt.Run(tool + " -D" + rule) })
		}
		t.Cleanup(func() { rt.Run("ip link del " + name + "0; ip netns del " + ns) })
	}
	rt.MustRun(t, "echo 1 > /proc/sys/net/ipv4/ip_forward; echo 1 > /proc/sys/net/ipv6/conf/all/forwarding")
}

func directDNS(t *testing.T, ns, zone string) *Process {
	t.Helper()
	p, err := rt.Spawn("dns-"+ns, "ip netns exec "+ns+" /opt/tmp/helper dns :53 "+zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(5 * time.Second) })
	return p
}

func queryNamespace(ns, network, server, name string) ([]string, error) {
	out, err := rt.Run("ip netns exec " + ns + " /opt/tmp/helper dnsquery " + network + " " + net.JoinHostPort(server, "53") + " " + name + " A")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, out)
	}
	var response struct {
		RCode   string   `json:"rcode"`
		Answers []string `json:"answers"`
	}
	if err = json.Unmarshal([]byte(out), &response); err != nil {
		return nil, err
	}
	if response.RCode != "NOERROR" {
		return nil, fmt.Errorf("DNS rcode %s", response.RCode)
	}
	return response.Answers, nil
}

func expectNamespaceDNS(t *testing.T, ns, network, server, name, answer string) {
	t.Helper()
	got, err := queryNamespace(ns, network, server, name)
	if err != nil || !slices.Equal(got, []string{answer}) {
		t.Fatalf("%s %s @%s: %v, %v; want %s", ns, network, server, got, err, answer)
	}
}

func TestProxyInterceptAllTraffic(t *testing.T) {
	proxyDNSNetwork(t)
	const name = "intercept.test"
	directZone := []byte(`[{"name":"intercept.test","type":"A","value":"203.0.113.200"}]`)
	rt.MustPut(t, "/opt/tmp/direct-dns.json", directZone, 0o644)
	directDNS(t, "mtdnsrns", "/opt/tmp/direct-dns.json")
	WaitFor(t, 10*time.Second, "external resolver", func() bool {
		got, err := queryNamespace("mtdnscns", "udp", "198.18.41.2", name)
		return err == nil && slices.Equal(got, []string{"203.0.113.200"})
	})
	StartDaemon(t, DaemonConfig{Mode: "proxy", Links: []string{"mtdnsc0"}, DisableAAAA: true, ShowAll: true})
	SetZone(t, ZoneRecord{Name: name, Type: "A", Value: "203.0.113.150"})
	// Default false still leaves external DNS untouched on both families.
	for _, network := range []string{"udp", "tcp"} {
		for _, server := range []string{"198.18.41.2", "2001:db8:41::2"} {
			expectNamespaceDNS(t, "mtdnscns", network, server, name, "203.0.113.200")
		}
	}
	g := api.CreateGroup(t, Group{Name: "DNS intercept", Interface: wan, Enable: ptr(true), Rules: &[]Rule{{Type: "domain", Rule: name, Enable: true}}})
	before := readProxySettings(t)
	updated := setProxySettings(t, true)
	if updated.Runtime.Mode != "proxy" || !updated.Settings.InterceptAll {
		t.Fatalf("settings=%+v", updated)
	}
	if status := api.Status(t, "PUT", proxyDNSPath, map[string]any{"revision": before.Revision, "settings": before.Settings}); status != 409 {
		t.Fatalf("stale save=%d", status)
	}
	seen := []string{}
	for i, network := range []string{"udp", "tcp"} {
		for j, server := range []string{"198.18.41.2", "2001:db8:41::2"} {
			answer := fmt.Sprintf("203.0.113.%d", 150+i*2+j)
			SetZone(t, ZoneRecord{Name: name, Type: "A", Value: answer})
			expectNamespaceDNS(t, "mtdnscns", network, server, name, answer)
			seen = append(seen, answer)
			waitMembers(t, ipsetName(g.ID, false), seen...)
		}
	}
	// An unselected segment keeps talking directly to the external resolver.
	expectNamespaceDNS(t, "mtdnsons", "udp", "198.18.41.2", name, "203.0.113.200")
	api.OK(t, "POST", "/system/hooks/netfilterd", map[string]string{"type": "update", "table": "nat"}, nil)
	expectNamespaceDNS(t, "mtdnscns", "tcp", "198.18.41.2", name, "203.0.113.153")
	Restart(t)
	if !readProxySettings(t).Settings.InterceptAll {
		t.Fatal("setting did not persist")
	}
	expectNamespaceDNS(t, "mtdnscns", "udp", "198.18.41.2", name, "203.0.113.153")
	// A DNS source exclusion must not remove ordinary routing for that host.
	routed := api.CreateGroup(t, Group{Name: "resolver subnet", Interface: "mtdnsr0", Enable: ptr(true), Rules: &[]Rule{{Type: "subnet", Rule: "198.18.41.2/32", Enable: true}}})
	setProxySettings(t, true, "198.18.40.2", "2001:db8:40::2")
	chain := "MT_" + routed.ID + "-0"
	rt.MustRun(t, "iptables -t mangle -Z "+chain)
	for _, network := range []string{"udp", "tcp"} {
		expectNamespaceDNS(t, "mtdnscns", network, "198.18.41.2", name, "203.0.113.200")
	}
	count := strings.TrimSpace(rt.MustRun(t, "iptables -t mangle -nvxL "+chain+" | awk '$3 == \"MARK\" {print $1}'"))
	if n, err := strconv.Atoi(count); err != nil || n == 0 {
		t.Fatalf("excluded DNS source lost group routing: MARK packets=%q", count)
	}
	setProxySettings(t, false)
	for _, tool := range []string{"iptables", "ip6tables"} {
		if rules := rt.MustRun(t, tool+"-save"); strings.Contains(rules, "MT_DNSRT") {
			t.Fatalf("disabled flag retained dispatcher: %s", rules)
		}
	}
	expectNamespaceDNS(t, "mtdnscns", "udp", "198.18.41.2", name, "203.0.113.200")
}

func TestProxyInterceptAllLocalUpstreamNoLoop(t *testing.T) {
	proxyDNSNetwork(t)
	const name = "local-resolver.test"
	rt.MustPut(t, "/opt/tmp/direct-dns.json", []byte(`[{"name":"local-resolver.test","type":"A","value":"203.0.113.210"}]`), 0o644)
	directDNS(t, "mtdnsons", "/opt/tmp/direct-dns.json")
	p, err := rt.Spawn("dns-forwarder", "ip netns exec mtdnsrns /opt/tmp/helper dnsforward :53 198.18.42.2:53")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(5 * time.Second) })
	WaitFor(t, 10*time.Second, "local forwarding resolver", func() bool {
		got, err := queryNamespace("mtdnscns", "udp", "198.18.41.2", name)
		return err == nil && slices.Equal(got, []string{"203.0.113.210"})
	})
	StartDaemon(t, DaemonConfig{Mode: "proxy", InterceptAll: true, Links: []string{"mtdnsc0", "mtdnsr0"}, Upstream: "198.18.41.2:53", ShowAll: true})
	for _, network := range []string{"udp", "tcp"} {
		expectNamespaceDNS(t, "mtdnscns", network, "198.18.42.2", name, "203.0.113.210")
	}
	rules := rt.MustRun(t, "iptables -t nat -S MT_DNSOR")
	if !strings.Contains(rules, "-s 198.18.41.2/32 -j RETURN") {
		t.Fatalf("resolved upstream not exempted: %s", rules)
	}
}

func TestProxyInterceptAllAutoTransitionAndDormant(t *testing.T) {
	for _, mode := range []string{"auto", "nfqueue"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "nfqueue" {
				requireNFQueue(t)
			}
			StartDaemon(t, DaemonConfig{Mode: mode})
			status := setProxySettings(t, true, "192.0.2.2")
			want := "proxy"
			if mode == "nfqueue" {
				want = "nfqueue"
			}
			if status.Runtime.Mode != want || !status.Settings.InterceptAll {
				t.Fatalf("settings=%+v", status)
			}
			if mode == "auto" {
				status = setProxySettings(t, false)
				if nfqueueSupported && status.Runtime.Mode != "nfqueue" {
					t.Fatal("auto did not return to NFQUEUE")
				}
			}
		})
	}
	StartDaemon(t, DaemonConfig{Mode: "proxy", DisableRemap53: true})
	status := setProxySettings(t, true, "192.0.2.2")
	if !status.Settings.InterceptAll || strings.Contains(rt.MustRun(t, "iptables -t nat -S"), "MT_DNSOR") {
		t.Fatal("disabled remap activated interception")
	}
}
