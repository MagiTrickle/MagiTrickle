package e2e

import (
	"strings"
	"testing"
	"time"
)

func TestConfigSaveAndReload(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "persist", Color: "#123456", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{
			{Type: "domain", Rule: "p.persist.test", Enable: true},
			{Type: "subnet", Rule: "192.0.2.50", Enable: false},
		}})
	off := api.CreateGroup(t, Group{Name: "disabled", Interface: lanIface, Enable: ptr(false)})
	api.Save(t)

	rulesYAML := rt.MustRun(t, "cat "+rulesPath)
	for _, want := range []string{"name: persist", "p.persist.test", "192.0.2.50", "enable: false", g.ID, off.ID} {
		if !strings.Contains(rulesYAML, want) {
			t.Errorf("saved rules.yaml misses %q:\n%s", want, rulesYAML)
		}
	}
	if appYAML := rt.MustRun(t, "cat "+configPath); strings.Contains(appYAML, "p.persist.test") {
		t.Errorf("config.yaml must not contain user rules:\n%s", appYAML)
	}

	d := Restart(t)
	_ = d
	got := api.Groups(t, true)
	if len(got) != 2 {
		t.Fatalf("after restart: %+v", got)
	}
	if got[0].ID != g.ID || got[0].Color != "#123456" || got[0].Interface != wan || len(*got[0].Rules) != 2 {
		t.Errorf("group 0 changed: %+v", got[0])
	}
	if got[1].ID != off.ID || *got[1].Enable {
		t.Errorf("disabled group changed: %+v", got[1])
	}
	if (*got[0].Rules)[1].Enable {
		t.Errorf("disabled rule became enabled")
	}
}

func TestSaveQueryParameter(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})
	before := rt.MustRun(t, "cat "+rulesPath)
	api.CreateGroup(t, Group{Name: "unsaved", Interface: wan})
	if after := rt.MustRun(t, "cat "+rulesPath); after != before {
		t.Errorf("rules.yaml changed without save=true")
	}
	var g Group
	api.OK(t, "POST", "/groups?save=true", Group{Name: "saved", Interface: wan}, &g)
	after := rt.MustRun(t, "cat "+rulesPath)
	if !strings.Contains(after, "name: saved") || !strings.Contains(after, "name: unsaved") {
		t.Errorf("save=true did not persist:\n%s", after)
	}
}

func TestUnsavedChangesAreLostOnRestart(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "volatile", Interface: wan})
	Restart(t)
	if got := api.Groups(t, false); len(got) != 0 {
		t.Errorf("unsaved group survived restart: %+v", got)
	}
}

// A group or rule without an "enable" key in config.yaml is loaded disabled.
func TestConfigEnableDefaultsToFalse(t *testing.T) {
	StartDaemonRaw(t, DaemonConfig{ShowAll: true, Groups: `  - id: aabbccdd
    name: legacy
    interface: ` + wan + `
    rules:
      - id: 11223344
        name: r
        type: domain
        rule: legacy.test
  - id: aabbccde
    name: explicit
    interface: ` + wan + `
    enable: true
    rules:
      - id: 11223345
        name: r
        type: domain
        rule: explicit.test
        enable: true
`}.YAML())
	g := api.Group(t, "aabbccdd")
	if g.Enable == nil || *g.Enable {
		t.Errorf("group without enable must be disabled: %+v", g)
	}
	var rules struct{ Rules []Rule }
	api.OK(t, "GET", "/groups/aabbccdd/rules", nil, &rules)
	if len(rules.Rules) != 1 || rules.Rules[0].Enable {
		t.Errorf("rule without enable must be disabled: %+v", rules.Rules)
	}
	if e := api.Group(t, "aabbccde"); e.Enable == nil || !*e.Enable {
		t.Errorf("explicit enable: true lost: %+v", e)
	}
	WaitFor(t, 5*time.Second, "ipset of the enabled group", func() bool { return ipsetExists(t, ipsetName("aabbccde", false)) })
	if ipsetExists(t, ipsetName("aabbccdd", false)) {
		t.Error("disabled group got an ipset")
	}

	// Startup migration splits the legacy monolithic file into config.yaml + rules.yaml
	// (dropping legacy rule "name" comments) and keeps a backup in config.yaml.bak.
	if bak := rt.MustRun(t, "cat "+configPath+".bak"); !strings.Contains(bak, "name: r") {
		t.Errorf("legacy backup missing original content:\n%s", bak)
	}
	api.Save(t)
	savedRules := rt.MustRun(t, "cat "+rulesPath)
	if strings.Contains(savedRules, "name: r") {
		t.Errorf("legacy rule name survived save:\n%s", savedRules)
	}
	if savedApp := rt.MustRun(t, "cat "+configPath); strings.Contains(savedApp, "groups:") {
		t.Errorf("legacy groups section stayed in config.yaml after save:\n%s", savedApp)
	}
}

func TestMissingConfigStartsWithDefaults(t *testing.T) {
	StopAll(t)
	rt.MustRun(t, "mv "+configPath+" /opt/tmp/config.bak 2>/dev/null; mv "+rulesPath+" /opt/tmp/rules.bak 2>/dev/null; rm -rf "+subCacheDir+"; true")
	t.Cleanup(func() {
		rt.Run("test -f /opt/tmp/config.bak && mv /opt/tmp/config.bak " + configPath + "; test -f /opt/tmp/rules.bak && mv /opt/tmp/rules.bak " + rulesPath)
	})
	d := spawnDaemon(t)
	if d.Exited() {
		t.Fatal("daemon died without config")
	}
	if got := api.Groups(t, false); len(got) != 0 {
		t.Errorf("default groups without config = %+v, want empty", got)
	}
	// First save creates both files.
	api.Save(t)
	rt.MustRun(t, "test -s "+configPath+" && test -s "+rulesPath)
}

// A graceful restart preserves non-expired DNS records in /tmp so ipsets are repopulated immediately.
func TestDNSCacheSurvivesRestart(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})
	g := api.CreateGroup(t, Group{Name: "dnscache", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "cached.persist.test", Enable: true}}})
	api.Save(t)

	SetZone(t, ZoneRecord{Name: "cached.persist.test", Type: "A", Value: "203.0.113.88", TTL: 120})
	query(t, "cached.persist.test", "A")
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.88")

	d := Restart(t)
	d.WaitLog(`restored cached DNS records`, 10*time.Second)
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.88")
}

// A config that cannot be used makes the daemon exit with an error and leave the file alone: starting on defaults
// would let the next save overwrite the user's groups.
func TestUnusableConfigStopsTheDaemon(t *testing.T) {
	for name, content := range map[string]string{
		"unparsable":          "app: [this is: not valid\n  yaml",
		"unsupported version": "configVersion: 9.9.9\napp:\n  showAllInterfaces: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			StopAll(t)
			rt.MustPut(t, configPath, []byte(content), 0o644)
			p, err := rt.Spawn("magitrickled-bad-config", daemonBin)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { p.Stop(5 * time.Second); StopAll(t) })
			WaitFor(t, 10*time.Second, "daemon to give up", p.Exited)
			if p.exitErr == nil {
				t.Error("daemon exited with status 0")
			}
			if out := stripANSI(p.Log.String()); !strings.Contains(out, "failed to load config file") {
				t.Errorf("no explanation in the output:\n%s", out)
			}
			if got := rt.MustRun(t, "cat "+configPath); got != content {
				t.Errorf("config.yaml was modified: %q", got)
			}
			if running(t) {
				t.Error("daemon keeps running")
			}
			if _, err := rt.Run("test -e " + pidFile); err == nil {
				t.Error("stale pid file left behind")
			}
		})
	}
}

// SIGHUP reloads config.yaml and rules.yaml in place without restarting the daemon; a broken file leaves the running state intact.
func TestSIGHUPReloadsConfigAndKeepsStateOnError(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{ShowAll: true})
	pid1 := pidOf(t)
	if pid1 == "" {
		t.Fatal("daemon pid not found")
	}

	g1 := api.CreateGroup(t, Group{Name: "before-hup", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "subnet", Rule: "198.51.100.76", Enable: true}}})
	api.Save(t)
	waitMembers(t, ipsetName(g1.ID, false), "198.51.100.76")

	reloadedRules := DaemonConfig{ShowAll: true, Groups: `  - id: aabbcc01
    name: after-hup
    interface: ` + wan + `
    enable: true
    rules:
      - id: 11223301
        type: subnet
        rule: 198.51.100.77
        enable: true
`}.RulesYAML()
	rt.MustPut(t, rulesPath, []byte(reloadedRules), 0o644)
	d.Signal("HUP")

	WaitFor(t, 10*time.Second, "groups reloaded on SIGHUP", func() bool {
		gs := api.Groups(t, false)
		return len(gs) == 1 && gs[0].ID == "aabbcc01" && gs[0].Name == "after-hup"
	})
	if pid2 := pidOf(t); pid2 != pid1 {
		t.Errorf("PID changed across SIGHUP: %s -> %s", pid1, pid2)
	}
	waitMembers(t, ipsetName("aabbcc01", false), "198.51.100.77")
	if ipsetExists(t, ipsetName(g1.ID, false)) {
		t.Errorf("old group ipset %s left after SIGHUP reload", g1.ID)
	}

	// Broken YAML on SIGHUP must be rejected while keeping the live state and ability to save.
	rt.MustPut(t, rulesPath, []byte("groups: [broken yaml\n"), 0o644)
	d.Signal("HUP")
	d.WaitLog(`failed to reload config`, 10*time.Second)
	if d.Exited() || pidOf(t) != pid1 {
		t.Fatalf("daemon died or restarted on bad SIGHUP (exited=%v pid=%s)", d.Exited(), pidOf(t))
	}
	if gs := api.Groups(t, false); len(gs) != 1 || gs[0].ID != "aabbcc01" {
		t.Fatalf("groups altered by failed SIGHUP: %+v", gs)
	}
	waitMembers(t, ipsetName("aabbcc01", false), "198.51.100.77")
	api.Save(t)
	if saved := rt.MustRun(t, "cat "+rulesPath); !strings.Contains(saved, "name: after-hup") {
		t.Errorf("Save after failed SIGHUP did not restore rules.yaml:\n%s", saved)
	}
}
