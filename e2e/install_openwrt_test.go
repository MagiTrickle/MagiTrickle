package e2e

import (
	"encoding/json"
	"os"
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
		rt.Run(initd + " stop >/dev/null 2>&1")
		StopAll(t)
		rt.Run(initd + " disable")
	})
}

func TestOpenWrtServiceIsEnabledByPackage(t *testing.T) {
	requireOpenWrt(t)
	restoreServiceState(t)
	// Reinstall keeps config.yaml, including HTTP auth enabled by earlier tests.
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	if out, err := pkgInstall(true); err != nil {
		t.Fatalf("package reinstall failed: %v\n%s", err, out)
	}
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
	checkConffiles(t)
	marker := DaemonConfig{LogLevel: "warn"}.AppYAML() + "# e2e-marker\n"
	rt.MustPut(t, configPath, []byte(marker), 0o644)
	rt.MustRun(t, "uci set magitrickle.main.e2e_marker=1 && uci commit magitrickle")
	t.Cleanup(func() {
		rt.Run("uci -q delete magitrickle.main.e2e_marker; uci commit magitrickle; rm -f " + configPath + ".apk-new " + uciConf + ".apk-new")
	})
	if out, err := pkgInstall(true); err != nil {
		t.Fatalf("package upgrade failed: %v\n%s", err, out)
	}
	if got := rt.MustRun(t, "cat "+configPath); !strings.Contains(got, "# e2e-marker") {
		t.Errorf("config.yaml was overwritten by the upgrade:\n%s", got)
	}
	if got := rt.MustRun(t, "uci get magitrickle.main.e2e_marker"); strings.TrimSpace(got) != "1" {
		t.Errorf("UCI config was overwritten by the upgrade: %q", got)
	}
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
	t.Cleanup(func() { _, _ = pkgInstall(false) })
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	rt.MustRun(t, initd+" start")
	WaitFor(t, 20*time.Second, "daemon and DNS interception", func() bool {
		return pidOf(t) != "" && jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR")
	})
	if out, err := pkgRemove(); err != nil {
		t.Fatalf("package remove failed: %v\n%s", err, out)
	}
	WaitFor(t, 20*time.Second, "daemon stopped by prerm", func() bool { return pidOf(t) == "" })
	if out, _ := rt.Run("iptables-save | grep -c MT_"); strings.TrimSpace(out) != "0" {
		t.Errorf("iptables rules left after removal: %s", out)
	}
}

// Upgrading in-place from r1 to r2 while the daemon is running under procd must preserve config.yaml and UCI,
// trigger post-upgrade (on apk) / postinst (on opkg), and restart magitrickled onto the new binary.
func TestOpenWrtLiveUpgrade(t *testing.T) {
	requireOpenWrt(t)
	upgradePath := os.Getenv("E2E_UPGRADE_PKG")
	if upgradePath == "" {
		t.Skip("E2E_UPGRADE_PKG is not set")
	}
	data, err := os.ReadFile(upgradePath)
	if err != nil {
		t.Fatalf("read E2E_UPGRADE_PKG: %v", err)
	}

	restoreServiceState(t)
	remoteUpgrade := "/opt/tmp/magitrickle-upgrade.ipk"
	if useAPK {
		remoteUpgrade = "/opt/tmp/magitrickle-upgrade.apk"
	}
	t.Cleanup(func() {
		rt.Run("uci -q delete magitrickle.main.e2e_marker; uci commit magitrickle; rm -f " +
			remoteUpgrade + " " + configPath + ".apk-new " + uciConf + ".apk-new")
		// Downgrade back to r1 so later tests see the base package revision.
		_, _ = pkgRemove()
		_, _ = pkgInstall(false)
	})

	StopAll(t)
	marker := DaemonConfig{LogLevel: "info"}.AppYAML() + "# e2e-upgrade-marker\n"
	rt.MustPut(t, configPath, []byte(marker), 0o644)
	rt.MustRun(t, "uci set magitrickle.main.e2e_marker=1 && uci commit magitrickle")
	rt.MustRun(t, initd+" enable && "+initd+" start")

	var pid1 string
	WaitFor(t, 20*time.Second, "initial daemon", func() bool {
		pid1 = pidOf(t)
		if pid1 == "" {
			return false
		}
		c, _, err := api.Do("GET", "/system/update", nil)
		return err == nil && c == 200
	})
	var info1 struct {
		InstalledRevision uint32 `json:"installed_revision"`
	}
	api.OK(t, "GET", "/system/update", nil, &info1)
	if info1.InstalledRevision != 1 {
		t.Fatalf("initial installed_revision = %d, want 1", info1.InstalledRevision)
	}

	rt.MustPut(t, remoteUpgrade, data, 0o644)
	if useAPK {
		rt.MustRun(t, "apk add --allow-untrusted "+remoteUpgrade+" 2>&1")
	} else {
		rt.MustRun(t, "opkg install "+remoteUpgrade+" 2>&1")
	}

	WaitFor(t, 30*time.Second, "upgraded daemon (revision 2)", func() bool {
		pid2 := pidOf(t)
		if pid2 == "" || pid2 == pid1 {
			return false
		}
		c, body, err := api.Do("GET", "/system/update", nil)
		if err != nil || c != 200 {
			return false
		}
		var info2 struct {
			InstalledRevision uint32 `json:"installed_revision"`
		}
		return json.Unmarshal(body, &info2) == nil && info2.InstalledRevision == 2
	})

	rt.MustRun(t, initd+" enabled")
	if got := rt.MustRun(t, "cat "+configPath); !strings.Contains(got, "# e2e-upgrade-marker") {
		t.Errorf("config.yaml was overwritten by live upgrade:\n%s", got)
	}
	if got := rt.MustRun(t, "uci get magitrickle.main.e2e_marker"); strings.TrimSpace(got) != "1" {
		t.Errorf("UCI config was overwritten by live upgrade: %q", got)
	}
}
