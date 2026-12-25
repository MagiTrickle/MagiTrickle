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
	apkInfo    = "/lib/apk/packages"
	// lanIface is the LAN bridge: a valid routing target that is always there.
	lanIface = "br-lan"

	useAPK    bool
	pkgOnDisk = "/opt/tmp/magitrickle.ipk"
)

func detectPkgManager() {
	if _, err := rt.Run("command -v apk >/dev/null 2>&1"); err == nil {
		useAPK = true
		pkgOnDisk = "/opt/tmp/magitrickle.apk"
		return
	}
	useAPK = false
	pkgOnDisk = "/opt/tmp/magitrickle.ipk"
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
		return rt.Run("opkg install --force-reinstall " + pkgOnDisk + " 2>&1")
	}
	return rt.Run("opkg install " + pkgOnDisk + " 2>&1")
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
	for _, f := range []string{configPath, pkgConf} {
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
	if useAPK {
		const dir = "/opt/tmp/pkg-extract"
		rt.MustRun(t, "rm -rf "+dir+" && mkdir -p "+dir+" && apk extract --allow-untrusted --destination "+dir+" "+pkgOnDisk+" >/dev/null")
		t.Cleanup(func() { rt.Run("rm -rf " + dir) })
		return rt.MustRun(t, "cat "+dir+configPath)
	}
	return rt.MustRun(t, "tar -xzOf "+pkgOnDisk+" ./data.tar.gz | tar -xzO ."+configPath)
}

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
