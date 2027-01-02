package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const uciConf = "/etc/config/magitrickle"

// Paths of the installed package; the scratch directory /opt/tmp is the tests' own.
var (
	daemonBin   = "/usr/bin/magitrickled"
	configPath  = "/etc/magitrickle/state/config.yaml"
	rulesPath   = "/etc/magitrickle/state/rules.yaml"
	subCacheDir = "/tmp/magitrickle/subscriptions"
	stateDir    = "/etc/magitrickle/state"
	shareDir   = "/usr/share/magitrickle"
	pidFile    = "/var/run/magitrickle.pid"
	sockFile   = "/var/run/magitrickle.sock"
	initd      = "/etc/init.d/magitrickle"
	opkgInfo   = "/usr/lib/opkg/info"
	apkInfo    = "/lib/apk/packages"
	// lanIface is the LAN bridge: a valid routing target that is always there.
	lanIface = "br-lan"

	isEntware  bool
	isKeenetic bool
	useAPK     bool
	pkgOnDisk  = "/opt/tmp/magitrickle.ipk"

	// Kernel capabilities detected on the running router in detectBoard.
	ipv6Supported  bool
	vethSupported  bool
	netnsSupported bool
	vpnLinkType    string
)

func detectPlatform() {
	switch strings.ToLower(os.Getenv("E2E_PLATFORM")) {
	case "keenetic":
		isEntware, isKeenetic = true, true
	case "entware":
		isEntware = true
	case "openwrt":
		isEntware, isKeenetic = false, false
	default:
		if _, err := rt.Run("command -v ndmc >/dev/null 2>&1"); err == nil {
			isEntware, isKeenetic = true, true
		} else if _, err := rt.Run("test -x /opt/bin/opkg"); err == nil {
			isEntware = true
		}
	}

	if isEntware {
		daemonBin = "/opt/bin/magitrickled"
		configPath = "/opt/var/lib/magitrickle/config.yaml"
		rulesPath = "/opt/var/lib/magitrickle/rules.yaml"
		stateDir = "/opt/var/lib/magitrickle"
		shareDir = "/opt/usr/share/magitrickle"
		pidFile = "/opt/var/run/magitrickle.pid"
		sockFile = "/opt/var/run/magitrickle.sock"
		initd = "/opt/etc/init.d/S99magitrickle"
		opkgInfo = "/opt/lib/opkg/info"
		lanIface = "br0"
		useAPK = false
		pkgOnDisk = "/opt/tmp/magitrickle.ipk"
		if os.Getenv("E2E_SSH_PASS") == "" {
			sshPass = "keenetic"
		}
		return
	}

	if _, err := rt.Run("command -v apk >/dev/null 2>&1"); err == nil {
		useAPK = true
		pkgOnDisk = "/opt/tmp/magitrickle.apk"
		return
	}
	useAPK = false
	pkgOnDisk = "/opt/tmp/magitrickle.ipk"
}

func requireOpenWrt(t testing.TB) {
	t.Helper()
	if isEntware {
		t.Skip("OpenWrt-only test")
	}
}

func requireKeenetic(t testing.TB) {
	t.Helper()
	if !isKeenetic {
		t.Skip("requires KeeneticOS (entware_kn)")
	}
}

func requireIPv6(t testing.TB) {
	t.Helper()
	if !ipv6Supported {
		t.Skip("IPv6 ip6tables/routing is not available on the emulated router")
	}
}

func requireVeth(t testing.TB) {
	t.Helper()
	if !vethSupported {
		t.Skip("veth is not supported by the emulated router kernel")
	}
}

func pkgInstall(reinstall bool) (string, error) {
	if useAPK {
		if reinstall {
			// apk skips same-version local files; del without --purge keeps modified /etc files.
			return rt.Run("apk del magitrickle >/dev/null 2>&1; apk add --allow-untrusted " + pkgOnDisk)
		}
		return rt.Run("apk add --allow-untrusted " + pkgOnDisk)
	}
	if reinstall {
		return rt.Run("opkg install --force-reinstall " + pkgOnDisk + " </dev/null 2>&1")
	}
	return rt.Run("opkg install " + pkgOnDisk + " </dev/null 2>&1")
}

func pkgRemove() (string, error) {
	if useAPK {
		return rt.Run("apk del magitrickle")
	}
	return rt.Run("opkg remove magitrickle")
}

func pkgCheckInstalled(t testing.TB) {
	t.Helper()
	if useAPK {
		if out := rt.MustRun(t, "apk info -e magitrickle"); !strings.Contains(out, "magitrickle") {
			t.Errorf("apk info -e: %s", out)
		}
		return
	}
	if out := rt.MustRun(t, "opkg status magitrickle"); !strings.Contains(out, "installed") {
		t.Errorf("opkg status: %s", out)
	}
}

func pkgFiles(t testing.TB) string {
	t.Helper()
	if useAPK {
		return rt.MustRun(t, "apk info -L magitrickle")
	}
	return rt.MustRun(t, "opkg files magitrickle")
}

func checkConffiles(t testing.TB) {
	t.Helper()
	infoDir := opkgInfo
	if useAPK {
		infoDir = apkInfo
	}
	conf := rt.MustRun(t, "cat "+infoDir+"/magitrickle.conffiles")
	lines := strings.Split(conf, "\n")
	want := []string{configPath, rulesPath}
	if !isEntware {
		want = append(want, uciConf)
	}
	for _, f := range want {
		matched := false
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == f || (strings.HasSuffix(line, "/") && strings.HasPrefix(f, line)) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("%s is not a conffile: %s", f, conf)
		}
	}
}

func pkgExtractConfig(t testing.TB) string {
	t.Helper()
	return pkgExtractFile(t, configPath)
}

func pkgExtractFile(t testing.TB, path string) string {
	t.Helper()
	if useAPK {
		const dir = "/opt/tmp/pkg-extract"
		rt.MustRun(t, "rm -rf "+dir+" && mkdir -p "+dir+" && apk extract --allow-untrusted --destination "+dir+" "+pkgOnDisk+" >/dev/null")
		t.Cleanup(func() { rt.Run("rm -rf " + dir) })
		return rt.MustRun(t, "cat "+dir+path)
	}
	return rt.MustRun(t, "tar -xzOf "+pkgOnDisk+" ./data.tar.gz | tar -xzO ."+path)
}

// newVPN creates a virtual device standing in for a tunnel: the daemon only looks at the device, its address and routes.
func newVPN(t testing.TB, dev string) {
	t.Helper()
	switch vpnLinkType {
	case "dummy":
		rt.MustRun(t, fmt.Sprintf("ip link add name %s type dummy && ip link set %s up", dev, dev))
	case "veth":
		peer := dev + "p"
		rt.MustRun(t, fmt.Sprintf("ip link add name %s type veth peer name %s && ip link set %s up && ip link set %s up", dev, peer, peer, dev))
	case "bridge":
		rt.MustRun(t, fmt.Sprintf("ip link add name %s type bridge && ip link set %s up", dev, dev))
	default:
		t.Skip("no virtual interface type available on the emulated router")
	}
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
	if isKeenetic {
		rt.MustRun(t, fmt.Sprintf("ndmc -c %s", shq("ip host "+name+" "+addr)))
		t.Cleanup(func() {
			rt.Run(fmt.Sprintf("ndmc -c %s", shq("no ip host "+name+" "+addr)))
		})
		WaitFor(t, 10*time.Second, "keenetic dns", func() bool {
			out, _ := rt.Run("dig +short +time=1 +tries=1 @127.0.0.1 " + name + " || dig +short +time=1 +tries=1 @192.168.1.1 " + name)
			return strings.Contains(out, addr)
		})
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
