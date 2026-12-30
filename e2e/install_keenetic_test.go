package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// The Entware/Keenetic package: S99magitrickle init script, netfilter.d hook, conffiles and live upgrade.

const keeneticNetfilterHook = "/opt/etc/ndm/netfilter.d/100-magitrickle"

func TestKeeneticNetfilterHookInstalled(t *testing.T) {
	requireKeenetic(t)
	out := rt.MustRun(t, "ls -l "+keeneticNetfilterHook)
	if !strings.HasPrefix(out, "-rwx") {
		t.Errorf("%s: unexpected mode: %s", keeneticNetfilterHook, out)
	}
	if files := pkgFiles(t); !strings.Contains(files, strings.TrimPrefix(keeneticNetfilterHook, "/")) {
		t.Errorf("netfilter.d hook is not listed in package:\n%s", files)
	}

	StartDaemon(t, DaemonConfig{ShowAll: true})
	WaitFor(t, 5*time.Second, "DNSOR jump", func() bool {
		return jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR")
	})

	// Simulate NDM flushing/rewriting nat PREROUTING and firing netfilter.d.
	rt.MustRun(t, "iptables -t nat -D PREROUTING -j MT_DNSOR")
	if jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR") {
		t.Fatal("failed to remove MT_DNSOR jump for hook test")
	}
	rt.MustRun(t, "type=iptables table=nat "+keeneticNetfilterHook)
	WaitFor(t, 10*time.Second, "MT_DNSOR restored by netfilter.d hook", func() bool {
		return jumpPresent(t, "iptables", "nat", "PREROUTING", "MT_DNSOR")
	})

	// Simulate NDM rewriting mangle PREROUTING and firing netfilter.d for table=mangle.
	rt.MustRun(t, "iptables -t mangle -D PREROUTING ! -i lo -j MT_ROUTING")
	rt.MustRun(t, "type=iptables table=mangle "+keeneticNetfilterHook)
	WaitFor(t, 10*time.Second, "MT_ROUTING restored by netfilter.d hook", func() bool {
		return containsLine(mtRules(t, "mangle", false), "-A PREROUTING ! -i lo -j MT_ROUTING")
	})
}

func TestKeeneticConfigSurvivesUpgrade(t *testing.T) {
	requireKeenetic(t)
	StopAll(t)
	checkConffiles(t)

	origPkgConf := rt.MustRun(t, "cat "+pkgConf)
	t.Cleanup(func() {
		_ = rt.Put(pkgConf, []byte(origPkgConf), 0o644)
		StopAll(t)
	})

	marker := DaemonConfig{LogLevel: "warn"}.AppYAML() + "# e2e-marker\n"
	rt.MustPut(t, configPath, []byte(marker), 0o644)
	rt.MustPut(t, pkgConf, []byte(origPkgConf+"\n# e2e-conf-marker\n"), 0o644)

	if out, err := pkgInstall(true); err != nil {
		t.Fatalf("package upgrade failed: %v\n%s", err, out)
	}
	StopAll(t)

	if got := rt.MustRun(t, "cat "+configPath); !strings.Contains(got, "# e2e-marker") {
		t.Errorf("config.yaml was overwritten by the upgrade:\n%s", got)
	}
	if got := rt.MustRun(t, "cat "+pkgConf); !strings.Contains(got, "# e2e-conf-marker") {
		t.Errorf("%s was overwritten by the upgrade:\n%s", pkgConf, got)
	}
}

func TestKeeneticRemoveStopsDaemon(t *testing.T) {
	requireKeenetic(t)
	t.Cleanup(func() {
		_, _ = pkgInstall(false)
		StopAll(t)
	})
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

// Upgrading in-place from r1 to r2 while magitrickled is running must preserve conffiles,
// run postinst (S99magitrickle restart), and land on revision 2.
func TestKeeneticLiveUpgrade(t *testing.T) {
	requireKeenetic(t)
	upgradePath := os.Getenv("E2E_UPGRADE_PKG")
	if upgradePath == "" {
		t.Skip("E2E_UPGRADE_PKG is not set")
	}
	data, err := os.ReadFile(upgradePath)
	if err != nil {
		t.Fatalf("read E2E_UPGRADE_PKG: %v", err)
	}

	const remoteUpgrade = "/opt/tmp/magitrickle-upgrade.ipk"
	origPkgConf := rt.MustRun(t, "cat "+pkgConf)
	t.Cleanup(func() {
		_ = rt.Put(pkgConf, []byte(origPkgConf), 0o644)
		rt.Run("rm -f " + remoteUpgrade)
		StopAll(t)
		// Downgrade back to r1 so later tests see the base package revision.
		_, _ = pkgRemove()
		_, _ = pkgInstall(false)
		StopAll(t)
	})

	StopAll(t)
	marker := DaemonConfig{LogLevel: "info"}.AppYAML() + "# e2e-upgrade-marker\n"
	rt.MustPut(t, configPath, []byte(marker), 0o644)
	rt.MustPut(t, pkgConf, []byte(origPkgConf+"\n# e2e-upgrade-conf\n"), 0o644)
	rt.MustRun(t, initd+" start")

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
	rt.MustRun(t, "opkg install "+remoteUpgrade+" </dev/null 2>&1")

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

	if got := rt.MustRun(t, "cat "+configPath); !strings.Contains(got, "# e2e-upgrade-marker") {
		t.Errorf("config.yaml was overwritten by live upgrade:\n%s", got)
	}
	if got := rt.MustRun(t, "cat "+pkgConf); !strings.Contains(got, "# e2e-upgrade-conf") {
		t.Errorf("%s was overwritten by live upgrade:\n%s", pkgConf, got)
	}
}
