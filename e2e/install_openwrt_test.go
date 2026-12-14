package e2e

import (
	"strings"
	"testing"
	"time"
)

// The OpenWrt package: procd service, UCI switch, conffiles that an upgrade must keep.

func pidOf(t testing.TB) string {
	t.Helper()
	out, _ := rt.Run("pidof magitrickled")
	return strings.TrimSpace(out)
}

// The package enables the service and starts it on install; tests start the daemon themselves.
func restoreServiceState(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		rt.Run("uci set magitrickle.main.enabled=1; uci commit magitrickle")
		StopAll(t)
		rt.Run(initd + " disable")
	})
}

func TestOpenWrtServiceIsEnabledByPackage(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	rt.MustRun(t, "opkg install --force-reinstall "+ipkOnDisk)
	rt.MustRun(t, initd+" enabled")
	WaitFor(t, 20*time.Second, "daemon started by the package", func() bool { return pidOf(t) != "" })
	WaitFor(t, 20*time.Second, "API", func() bool {
		c, _, err := api.Do("GET", "/groups", nil)
		return err == nil && c == 200
	})
}

func TestOpenWrtUCIDisabledDoesNotStart(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	StopAll(t)
	rt.MustRun(t, "uci set magitrickle.main.enabled=0 && uci commit magitrickle")
	rt.MustRun(t, initd+" start")
	time.Sleep(3 * time.Second)
	if pid := pidOf(t); pid != "" {
		t.Fatalf("daemon started with option enabled 0 (pid %s)", pid)
	}
	rt.MustRun(t, "uci set magitrickle.main.enabled=1 && uci commit magitrickle")
	rt.MustRun(t, initd+" start")
	WaitFor(t, 20*time.Second, "daemon with option enabled 1", func() bool { return pidOf(t) != "" })
}

// procd restarts a daemon that died.
func TestOpenWrtProcdRespawnsKilledDaemon(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	rt.MustRun(t, initd+" start")
	var first string
	WaitFor(t, 20*time.Second, "daemon", func() bool { first = pidOf(t); return first != "" })
	rt.MustRun(t, "kill -9 "+first)
	WaitFor(t, 30*time.Second, "respawned daemon", func() bool {
		pid := pidOf(t)
		if pid == "" || pid == first {
			return false
		}
		c, _, err := api.Do("GET", "/groups", nil)
		return err == nil && c == 200
	})
	// The stale PID file and socket of the killed instance must not stop the new one from taking over.
	if out := rt.MustRun(t, "cat "+pidFile); strings.TrimSpace(out) != pidOf(t) {
		t.Errorf("pid file %q does not name the running daemon %s", out, pidOf(t))
	}
}

// conffiles of the package: the user's config.yaml and the UCI file stay as they are on upgrade.
func TestOpenWrtConfigSurvivesUpgrade(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	StopAll(t)
	conf := rt.MustRun(t, "cat "+opkgInfo+"/magitrickle.conffiles")
	for _, f := range []string{configPath, pkgConf} {
		if !strings.Contains(conf, f) {
			t.Errorf("%s is not a conffile: %s", f, conf)
		}
	}
	marker := DaemonConfig{LogLevel: "warn"}.YAML() + "# e2e-marker\n"
	rt.MustPut(t, configPath, []byte(marker), 0o644)
	rt.MustRun(t, "uci set magitrickle.main.user=e2euser && uci commit magitrickle")
	rt.MustRun(t, "opkg install --force-reinstall "+ipkOnDisk+" 2>&1")
	if got := rt.MustRun(t, "cat "+configPath); !strings.Contains(got, "# e2e-marker") {
		t.Errorf("config.yaml was overwritten by the upgrade:\n%s", got)
	}
	if got := rt.MustRun(t, "uci get magitrickle.main.user"); strings.TrimSpace(got) != "e2euser" {
		t.Errorf("UCI config was overwritten by the upgrade: %q", got)
	}
	rt.MustRun(t, "uci set magitrickle.main.user=root && uci commit magitrickle")
}

// sysupgrade keeps what keep.d lists, so the config must be there.
func TestOpenWrtSysupgradeKeepList(t *testing.T) {
	requireOpenWrt(t)
	keep := rt.MustRun(t, "cat /lib/upgrade/keep.d/magitrickle")
	for _, want := range []string{"/etc/magitrickle"} {
		if !strings.Contains(keep, want) {
			t.Errorf("keep.d does not list %s: %s", want, keep)
		}
	}
}

// Removing the package stops the daemon (prerm) and takes the DNS interception with it.
func TestOpenWrtRemoveStopsDaemon(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	t.Cleanup(func() { rt.Run("opkg install " + ipkOnDisk) })
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	rt.MustRun(t, initd+" start")
	WaitFor(t, 20*time.Second, "daemon", func() bool { return pidOf(t) != "" })
	rt.MustRun(t, "opkg remove magitrickle")
	WaitFor(t, 15*time.Second, "daemon stopped by prerm", func() bool { return pidOf(t) == "" })
	if out, _ := rt.Run("iptables-save | grep -c MT_"); strings.TrimSpace(out) != "0" {
		t.Errorf("iptables rules left after removal: %s", out)
	}
}
