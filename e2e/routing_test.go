package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func routeTable(t testing.TB, v6 bool, table int) string {
	t.Helper()
	ip := "ip"
	if v6 {
		ip = "ip -6"
	}
	out, _ := rt.Run(fmt.Sprintf("%s route show table %d", ip, table))
	return out
}

func TestRoutingTableForTunnel(t *testing.T) {
	newVPN(t, "nwg5")
	StartDaemon(t, DaemonConfig{})
	api.CreateGroup(t, Group{Name: "vpn", Interface: "nwg5", Enable: ptr(true)})

	WaitFor(t, 5*time.Second, "route", func() bool { return strings.Contains(routeTable(t, false, firstTable), "default dev nwg5") })
	v4 := routeTable(t, false, firstTable)
	if !strings.Contains(v4, "default dev nwg5") || !strings.Contains(v4, "metric 10") || !strings.Contains(v4, "blackhole default") || !strings.Contains(v4, "metric 20") {
		t.Errorf("v4 table: %s", v4)
	}
	if ipv6Supported {
		v6 := routeTable(t, true, firstTable)
		if !strings.Contains(v6, "default dev nwg5") || !strings.Contains(v6, "blackhole default") {
			t.Errorf("v6 table: %s", v6)
		}
	}
}

// Traffic must never leak to the main table when the tunnel is gone: the blackhole route has the higher metric.
func TestBlackholeGroup(t *testing.T) {
	UseDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "bh", Interface: "blackhole", Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "chains", func() bool { return count(mtRules(t, "filter", false), g.ID) > 0 })

	table := routeTable(t, false, firstTable)
	if strings.TrimSpace(table) != "blackhole default  metric 20" && !strings.Contains(table, "blackhole default") {
		t.Errorf("table: %q", table)
	}
	if strings.Contains(table, " dev ") {
		t.Errorf("blackhole group has a device route: %q", table)
	}
	s := snapshot(t)
	if containsLine(s.filter4, "ACCEPT") {
		t.Errorf("blackhole group accepts forwarded traffic: %v", s.filter4)
	}
	if containsLine(s.nat4, "MASQUERADE") {
		t.Errorf("blackhole group masquerades traffic: %v", s.nat4)
	}
	if !containsLine(s.mangle4, "--set-xmark") {
		t.Errorf("blackhole group does not mark traffic: %v", s.mangle4)
	}
}

func TestGatewayRouteOnEthernetInterface(t *testing.T) {
	// The WAN may still be coming back after an earlier link toggle.
	var lastOut string
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := rt.Run("ip route replace default via 10.0.2.2 dev " + wan + " metric 500")
		if err == nil {
			break
		}
		lastOut = strings.TrimSpace(out)
		if time.Now().After(deadline) {
			state, _ := rt.Run("ip addr show dev " + wan + "; ip route; ip link show dev " + wan)
			t.Fatalf("WAN subnet route: %v: %s\nstate of the router:\n%s", err, lastOut, state)
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Cleanup(func() { rt.Run("ip route del default via 10.0.2.2 dev " + wan + " metric 500") })

	StartDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "wan", Interface: wan, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "route with gateway", func() bool {
		return strings.Contains(routeTable(t, false, firstTable), "default via 10.0.2.2 dev "+wan)
	})
}

// A tunnel that comes up after the daemon started (VPN reconnect) gets its route back via the netlink watcher.
func TestRouteAppearsWhenInterfaceComesUp(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	api.CreateGroup(t, Group{Name: "late", Interface: "nwg7", Enable: ptr(true)})
	d.WaitLog(`interface not found`, 5*time.Second)
	if strings.Contains(routeTable(t, false, firstTable), "nwg7") {
		t.Fatal("route to a nonexistent interface")
	}

	newVPN(t, "nwg7")
	WaitFor(t, 20*time.Second, "route via nwg7", func() bool {
		return strings.Contains(routeTable(t, false, firstTable), "default dev nwg7")
	})
}

func TestRouteRestoredAfterInterfaceFlap(t *testing.T) {
	settleAfter(t)
	newVPN(t, "nwg5")
	StartDaemon(t, DaemonConfig{})
	api.CreateGroup(t, Group{Name: "flap", Interface: "nwg5", Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "route", func() bool { return strings.Contains(routeTable(t, false, firstTable), "default dev nwg5") })

	setInterface(t, "nwg5", false)
	rt.Run(fmt.Sprintf("ip route flush table %d", firstTable)) // whatever the kernel did to the table
	setInterface(t, "nwg5", true)
	WaitFor(t, 20*time.Second, "route after link up", func() bool {
		return strings.Contains(routeTable(t, false, firstTable), "default dev nwg5")
	})
}

func TestAddressChangeIsHandled(t *testing.T) {
	newVPN(t, "nwg5")
	d := StartDaemon(t, DaemonConfig{})
	api.CreateGroup(t, Group{Name: "addr", Interface: "nwg5", Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "route", func() bool { return strings.Contains(routeTable(t, false, firstTable), "default dev nwg5") })

	rt.MustRun(t, "ip addr add 10.99.0.1/24 dev nwg5")
	d.WaitLog(`interface address changed.*nwg5`, 5*time.Second)
	if d.Exited() {
		t.Fatal("daemon died")
	}
	if !strings.Contains(routeTable(t, false, firstTable), "default dev nwg5") {
		t.Errorf("route lost after address change: %s", routeTable(t, false, firstTable))
	}
}

func TestInterfaceListShowsTunnels(t *testing.T) {
	// Try creating a real POINTOPOINT tunnel interface (filterManaged only exposes FlagPointToPoint).
	settleAfter(t)
	ptpDev := ""
	for _, tc := range []struct {
		name string
		add  string
		del  string
	}{
		{"mttun0", "ip tuntap add dev mttun0 mode tun && ip link set mttun0 up", "ip tuntap del dev mttun0 mode tun"},
		{"mtgre0", "ip tunnel add mtgre0 mode gre local 192.168.1.1 remote 192.0.2.99 && ip link set mtgre0 up", "ip tunnel del mtgre0"},
		{"mtipip0", "ip tunnel add mtipip0 mode ipip local 192.168.1.1 remote 192.0.2.99 && ip link set mtipip0 up", "ip tunnel del mtipip0"},
	} {
		if _, err := rt.Run(tc.add); err == nil {
			ptpDev = tc.name
			delCmd := tc.del
			t.Cleanup(func() { rt.Run(delCmd) })
			break
		}
		rt.Run(tc.del)
	}
	StartDaemon(t, DaemonConfig{})

	var res struct {
		Interfaces []struct{ ID, Name string }
	}
	api.OK(t, "GET", "/system/interfaces", nil, &res)
	byID := map[string]string{}
	for _, i := range res.Interfaces {
		byID[i.ID] = i.Name
	}
	if _, ok := byID["blackhole"]; !ok || res.Interfaces[0].ID != "blackhole" {
		t.Errorf("blackhole must come first: %+v", res.Interfaces)
	}
	for _, hidden := range []string{wan, lanIface, "lo"} {
		if _, ok := byID[hidden]; ok {
			t.Errorf("%s must not be offered as a routing target by default", hidden)
		}
	}
	if ptpDev != "" {
		if _, ok := byID[ptpDev]; !ok {
			t.Errorf("point-to-point tunnel %s missing from /system/interfaces: %+v", ptpDev, res.Interfaces)
		}
	}
}

func TestInterfaceListShowAll(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	var res struct {
		Interfaces []struct{ ID, Name string }
	}
	api.OK(t, "GET", "/system/interfaces", nil, &res)
	byID := map[string]string{}
	for _, i := range res.Interfaces {
		byID[i.ID] = i.Name
	}
	for _, want := range []string{"blackhole", wan, lanIface, "lo"} {
		if _, ok := byID[want]; !ok {
			t.Errorf("%s missing with showAllInterfaces", want)
		}
	}
}

const gwDev = "mtgw0"

// newGatewayInterface creates an Ethernet-like interface whose gateway is known from a route in the main table.
func newGatewayInterface(t *testing.T) (addGateway func()) {
	t.Helper()
	requireVeth(t)
	settleAfter(t)
	rt.MustRun(t, "ip link add "+gwDev+" type veth peer name mtgw1 && ip addr add 10.77.0.2/24 dev "+gwDev+
		" && ip link set mtgw1 up && ip link set "+gwDev+" up")
	t.Cleanup(func() { rt.Run("ip link del " + gwDev) })
	addGateway = func() {
		t.Helper()
		rt.MustRun(t, "ip route replace 10.78.0.0/24 via 10.77.0.1 dev "+gwDev)
	}
	addGateway()
	return addGateway
}

func hasGatewayRoute(t *testing.T) bool {
	return strings.Contains(routeTable(t, false, firstTable), "default via 10.77.0.1 dev "+gwDev)
}

// The kernel drops the route when the interface goes down, and the gateway is the same when it is back. As with DHCP,
// it appears later than the link and the address do, when no more events follow.
func TestGatewayRouteRestoredAfterFlap(t *testing.T) {
	addGateway := newGatewayInterface(t)
	StartDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "gw", Interface: gwDev, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "route with gateway", func() bool { return hasGatewayRoute(t) })

	t.Run("gateway is back at once", func(t *testing.T) {
		rt.MustRun(t, "ip link set "+gwDev+" down; ip link set "+gwDev+" up; ip route replace 10.78.0.0/24 via 10.77.0.1 dev "+gwDev)
		WaitFor(t, 15*time.Second, "route after flap", func() bool { return hasGatewayRoute(t) })
	})
	t.Run("gateway is back later", func(t *testing.T) {
		rt.MustRun(t, "ip link set "+gwDev+" down; ip link set "+gwDev+" up")
		time.Sleep(5 * time.Second)
		if hasGatewayRoute(t) {
			t.Fatal("gateway route without a gateway: the test proves nothing")
		}
		addGateway()
		WaitFor(t, 75*time.Second, "route after the gateway appeared", func() bool { return hasGatewayRoute(t) })
	})
}

// A burst of events the daemon has no time to read overflows its netlink socket. It must subscribe again, neither
// spinning on the dead subscription nor missing later events.
func TestNetlinkOverflow(t *testing.T) {
	newGatewayInterface(t)
	d := StartDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "gw", Interface: gwDev, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "route with gateway", func() bool { return hasGatewayRoute(t) })

	rt.MustRun(t, "ip link add mtflood0 type dummy || ip link add mtflood0 type veth peer name mtflood1")
	t.Cleanup(func() { rt.Run("ip link del mtflood0") })
	rt.MustRun(t, "killall -STOP magitrickled")
	t.Cleanup(func() { rt.Run("killall -CONT magitrickled") })
	// Stop once both netlink sockets have dropped messages. Match the daemon's
	// socket inodes because /proc/net/netlink also lists other subscribers.
	// If the kernel lacks these counters, send the full 1,500 pairs.
	rt.MustRun(t, `
i=0
while [ "$i" -lt 300 ]; do
	echo link set mtflood0 up
	echo link set mtflood0 down
	i=$((i+1))
done > /opt/tmp/flood || exit 1
for batch in 1 2 3 4 5; do
	ip -batch /opt/tmp/flood || exit 1
	if ls -l /proc/$(pidof magitrickled)/fd | awk '
		NR == FNR {owned[$NF] = 1; next}
		$2 == 0 && $9 > 0 && ("socket:[" $10 "]" in owned) {dropped[$4] = 1}
		END {exit !(dropped["00000001"] && dropped["00000110"])}
	' - /proc/net/netlink; then
		break
	fi
done`)
	// Happens while nobody listens: only the resync after the new subscription can repair it.
	rt.MustRun(t, "ip link set "+gwDev+" down; ip link set "+gwDev+" up; ip route replace 10.78.0.0/24 via 10.77.0.1 dev "+gwDev)
	rt.MustRun(t, "killall -CONT magitrickled")

	d.WaitLog("netlink subscription is broken, resubscribing", 15*time.Second)
	WaitFor(t, 20*time.Second, "route repaired after the overflow", func() bool { return hasGatewayRoute(t) })

	ticks := func() (n int) {
		out := rt.MustRun(t, "awk '{print $14+$15}' /proc/$(pidof magitrickled)/stat")
		if _, err := fmt.Sscan(out, &n); err != nil {
			t.Fatalf("cpu time %q: %v", out, err)
		}
		return n
	}
	// The debounced retryLoop (2 s) may still run right after the route is
	// repaired; a spinning subscription keeps burning CPU across windows.
	before := ticks()
	var used int
	for range 3 {
		time.Sleep(5 * time.Second)
		after := ticks()
		used = after - before
		if used <= 150 {
			return
		}
		before = after
	}
	t.Errorf("idle daemon used %d CPU ticks in 5 s", used)
}

// If firmware or an external tool deletes a group's ip rule, a netfilter.d refresh restores it without duplicates
// and without disturbing unrelated foreign ip rules.
func TestMissingIPRuleRestored(t *testing.T) {
	// Place a foreign rule at an explicit priority before our rule is deleted and restored.
	rt.MustRun(t, "ip rule add pref 500 from 198.51.100.77 lookup 200")
	t.Cleanup(func() { rt.Run("ip rule del pref 500 from 198.51.100.77 lookup 200") })

	d := UseDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "rule-heal", Interface: wan, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "fwmark ip rule", func() bool {
		return strings.Contains(mtIPRules(t, false), fmt.Sprintf("0x%x", firstMark))
	})
	// Let startup syncKeeneticPolicy + 2s netlink debounce flush before deleting the rule.
	time.Sleep(3 * time.Second)

	// Delete and verify absence in one SSH call so a concurrent netlink/NDM event cannot race between two SSH sessions.
	rt.MustRun(t, fmt.Sprintf(`prio=$(ip rule | awk '/0x%x/ {gsub(":", "", $1); print $1; exit}'); [ -n "$prio" ] && (ip rule del pref "$prio" 2>/dev/null || ip rule del priority "$prio") && ! ip rule | grep -q '0x%x'`, firstMark, firstMark))

	if code := api.Status(t, "POST", "/system/hooks/netfilterd", map[string]string{"type": "iptables", "table": "mangle"}); code != 200 {
		t.Fatalf("netfilterd hook = %d, want 200", code)
	}
	d.WaitLog(`restored missing ip rule`, 10*time.Second)
	WaitFor(t, 10*time.Second, "ip rule restored", func() bool {
		return strings.Contains(mtIPRules(t, false), fmt.Sprintf("0x%x", firstMark))
	})

	// A second refresh must not add a duplicate ip rule.
	if code := api.Status(t, "POST", "/system/hooks/netfilterd", map[string]string{"type": "iptables", "table": "mangle"}); code != 200 {
		t.Fatalf("2nd netfilterd hook = %d, want 200", code)
	}
	time.Sleep(3 * time.Second)
	if n := strings.Count(mtIPRules(t, false), fmt.Sprintf("0x%x", firstMark)); n != 1 {
		t.Errorf("fwmark rule count after 2nd refresh = %d, want 1:\n%s", n, mtIPRules(t, false))
	}
	if all := rt.MustRun(t, "ip rule"); !strings.Contains(all, "500:") || !strings.Contains(all, "198.51.100.77") {
		t.Errorf("foreign ip rule at pref 500 was disturbed:\n%s", all)
	}
}

// Switching a group's interface on the fly (VPN -> blackhole -> VPN -> deleted) must redirect or drop real traffic
// for both IPv4 and IPv6 without restarting the daemon.
func TestDataPlaneInterfaceSwitchAndIPv6Blackhole(t *testing.T) {
	fakeIPNetwork(t)
	StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true})

	rules := []Rule{{Type: "subnet", Rule: cdnAddr4, Enable: true}}
	if ipv6Supported {
		rules = append(rules, Rule{Type: "subnet6", Rule: cdnAddr6, Enable: true})
	}
	g := api.CreateGroup(t, Group{
		Name:      "dp-switch",
		Interface: "mtvpn0",
		Enable:    ptr(true),
		Rules:     &rules,
	})

	expectPath(t, "initial vpn v4", cdnAddr4, "mtvpn1")
	if ipv6Supported {
		expectPath(t, "initial vpn v6", cdnAddr6, "mtvpn1")
	}

	// Switch to blackhole: both IPv4 and IPv6 packets must be dropped.
	g.Interface = "blackhole"
	api.OK(t, "PUT", "/groups/"+g.ID, g, nil)
	if got := askCDN(cdnAddr4); !strings.HasPrefix(got, "no answer") {
		t.Errorf("blackhole v4 leaked: got %q", got)
	}
	if ipv6Supported {
		if got := askCDN(cdnAddr6); !strings.HasPrefix(got, "no answer") {
			t.Errorf("blackhole v6 leaked: got %q", got)
		}
	}

	// Switch back to VPN: traffic resumes over mtvpn1.
	g.Interface = "mtvpn0"
	api.OK(t, "PUT", "/groups/"+g.ID, g, nil)
	expectPath(t, "restored vpn v4", cdnAddr4, "mtvpn1")
	if ipv6Supported {
		expectPath(t, "restored vpn v6", cdnAddr6, "mtvpn1")
	}

	// Delete group: traffic returns to the direct path.
	api.OK(t, "DELETE", "/groups/"+g.ID, nil, nil)
	expectPath(t, "deleted group direct v4", cdnAddr4, "mtdir1")
	if ipv6Supported {
		expectPath(t, "deleted group direct v6", cdnAddr6, "mtdir1")
	}
}
