package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Paths of the installed package; the scratch directory /opt/tmp is the tests' own.
var (
	daemonBin  = "/usr/bin/magitrickled"
	configPath = "/etc/magitrickle/state/config.yaml"
	stateDir   = "/etc/magitrickle/state"
	shareDir   = "/usr/share/magitrickle"
	pidFile    = "/var/run/magitrickle.pid"
	sockFile   = "/var/run/magitrickle.sock"
	initd      = "/etc/init.d/magitrickle"
	pkgConf    = "/etc/config/magitrickle"
	opkgInfo   = "/usr/lib/opkg/info"
	// lanIface is the LAN bridge: a valid routing target that is always there.
	lanIface = "br-lan"

	ipkOnDisk = "/opt/tmp/magitrickle.ipk"
)

// newVPN creates a dummy device standing in for a tunnel: the daemon only looks at the device, its address and routes.
func newVPN(t testing.TB, dev string) {
	t.Helper()
	rt.MustRun(t, fmt.Sprintf("ip link add name %s type dummy && ip link set %s up", dev, dev))
	t.Cleanup(func() { rt.Run("ip link del " + dev) })
}

func setInterface(t testing.TB, dev string, up bool) {
	t.Helper()
	state := "down"
	if up {
		state = "up"
	}
	rt.MustRun(t, "ip link set "+dev+" "+state)
}

// staticHost makes the router's own resolver answer name with addr.
func staticHost(t testing.TB, name, addr string) {
	t.Helper()
	entry := fmt.Sprintf("/%s/%s", name, addr)
	rt.MustRun(t, fmt.Sprintf("uci add_list dhcp.@dnsmasq[0].address='%s' && uci commit dhcp && /etc/init.d/dnsmasq restart", entry))
	t.Cleanup(func() {
		rt.Run(fmt.Sprintf("uci del_list dhcp.@dnsmasq[0].address='%s'; uci commit dhcp; /etc/init.d/dnsmasq restart", entry))
	})
	WaitFor(t, 10*time.Second, "dnsmasq", func() bool {
		out, _ := rt.Run("dig +short +time=1 +tries=1 @127.0.0.1 " + name)
		return strings.Contains(out, addr)
	})
}
