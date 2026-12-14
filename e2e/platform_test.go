package e2e

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// E2E_PLATFORM picks the router the suite runs against: "keenetic" (default, emulated KN-1012 with Entware) or
// "openwrt" (OpenWrt x86_64 under QEMU/KVM, see emulator-openwrt.sh).
var (
	platform   = envOr("E2E_PLATFORM", "keenetic")
	isKeenetic = platform == "keenetic"
	isOpenWrt  = platform == "openwrt"
)

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func pick(keenetic, openwrt string) string {
	if isOpenWrt {
		return openwrt
	}
	return keenetic
}

// Paths of the installed package; the scratch directory /opt/tmp is the tests' own and exists on both platforms.
var (
	daemonBin  = pick("/opt/bin/magitrickled", "/usr/bin/magitrickled")
	configPath = pick("/opt/var/lib/magitrickle/config.yaml", "/etc/magitrickle/state/config.yaml")
	stateDir   = pick("/opt/var/lib/magitrickle", "/etc/magitrickle/state")
	passwdFile = pick("/opt/etc/passwd", "/etc/passwd")
	shareDir   = pick("/opt/usr/share/magitrickle", "/usr/share/magitrickle")
	pidFile    = pick("/opt/var/run/magitrickle.pid", "/var/run/magitrickle.pid")
	sockFile   = pick("/opt/var/run/magitrickle.sock", "/var/run/magitrickle.sock")
	initd      = pick("/opt/etc/init.d/S99magitrickle", "/etc/init.d/magitrickle")
	pkgConf    = pick("/opt/etc/config/magitrickle.conf", "/etc/config/magitrickle")
	opkgInfo   = pick("/opt/lib/opkg/info", "/usr/lib/opkg/info")
	// lanIface is the LAN bridge: a valid routing target that is always there.
	lanIface = pick("br0", "br-lan")

	ipkOnDisk = "/opt/tmp/magitrickle.ipk"
)

// requireKeenetic skips a test that depends on KeeneticOS (ndm, RCI, the netfilter.d hook, Entware packaging).
func requireKeenetic(t testing.TB) {
	t.Helper()
	if !isKeenetic {
		t.Skip("needs KeeneticOS (ndm / RCI / Entware); not available on " + platform)
	}
}

// requireOpenWrt skips a test of OpenWrt packaging.
func requireOpenWrt(t testing.TB) {
	t.Helper()
	if !isOpenWrt {
		t.Skip("OpenWrt-only test")
	}
}

var vpnDigits = regexp.MustCompile(`\d+$`)

// vpnDev is the kernel name of the tunnel that newVPN creates for a Keenetic id such as "Wireguard5".
func vpnDev(id string) string { return "nwg" + vpnDigits.FindString(id) }

// newVPN creates a tunnel interface, nwgN in the kernel. On Keenetic ndm makes a Wireguard interface with a
// description; elsewhere a dummy device stands in for it (the daemon only looks at the device, its address and its
// routes).
func newVPN(t testing.TB, id, desc string) {
	t.Helper()
	if isKeenetic {
		rci.CreateWireguard(t, id, desc)
		t.Cleanup(func() { rci.DeleteInterface(t, id) })
		return
	}
	dev := vpnDev(id)
	rt.MustRun(t, fmt.Sprintf("ip link add name %s type dummy && ip link set %s up", dev, dev))
	t.Cleanup(func() { rt.Run("ip link del " + dev) })
}

// setInterface brings an interface known by its Keenetic name (the WAN, "Wireguardn") up or down.
func setInterface(t testing.TB, rciName string, up bool) {
	t.Helper()
	if isKeenetic {
		rci.SetInterface(t, rciName, up)
		return
	}
	dev := wan
	if rciName != wanRCI {
		dev = vpnDev(rciName)
	}
	state := "down"
	if up {
		state = "up"
	}
	rt.MustRun(t, "ip link set "+dev+" "+state)
}

// staticHost makes the router's own resolver answer name with addr.
func staticHost(t testing.TB, name, addr string) {
	t.Helper()
	if isKeenetic {
		rci.StaticHost(t, name, addr)
		return
	}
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
