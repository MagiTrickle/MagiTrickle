package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func running(t testing.TB) bool {
	t.Helper()
	_, err := rt.Run("pidof magitrickled")
	return err == nil
}

func TestPackageFiles(t *testing.T) {
	StopAll(t)
	executables := map[string]string{daemonBin: "-rwxr-xr-x", initd: "-rwxr-xr-x"}
	for path, mode := range executables {
		out := rt.MustRun(t, "ls -l "+path)
		if !strings.HasPrefix(out, mode[:4]) || !strings.Contains(out, "x") {
			t.Errorf("%s: unexpected mode: %s", path, out)
		}
	}
	paths := []string{
		configPath,
		rulesPath,
		shareDir + "/skins/default/index.html",
	}
	if !isEntware {
		paths = append(paths, uciConf)
	}
	for _, path := range paths {
		rt.MustRun(t, "test -f "+path)
	}
	pkgCheckInstalled(t)
	if out := pkgFiles(t); !strings.Contains(out, strings.TrimPrefix(initd, "/")) {
		t.Errorf("init script is not listed in package: %s", out)
	}
	checkConffiles(t)
	if out := rt.MustRun(t, "head -c 4 "+daemonBin); out != "\x7fELF" {
		t.Errorf("daemon is not an ELF binary: %x", out)
	}
}

func TestDefaultConfigIsValid(t *testing.T) {
	// The config shipped in the package must be accepted by the daemon as is.
	StopAll(t)
	pristineApp := pkgExtractFile(t, configPath)
	pristineRules := pkgExtractFile(t, rulesPath)
	rt.Run("rm -rf /tmp/magitrickle/dns-cache.gob " + subCacheDir)
	rt.MustPut(t, configPath, []byte(pristineApp), 0o644)
	rt.MustPut(t, rulesPath, []byte(pristineRules), 0o644)
	d := spawnDaemonInternal(t, "", pristineApp, true)
	d.WaitLog("Starting HTTP server", 10*time.Second)
	groups := api.Groups(t, true)
	if len(groups) == 0 {
		t.Fatalf("packaged config has no example groups")
	}
}

func TestInitScript(t *testing.T) {
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)

	rt.MustRun(t, initd+" start")
	WaitFor(t, 10*time.Second, "daemon to start", func() bool { return running(t) })
	WaitFor(t, 10*time.Second, "API", func() bool {
		c, _, err := api.Do("GET", "/groups", nil)
		return err == nil && c == 200
	})
	pid1 := strings.TrimSpace(rt.MustRun(t, "cat "+pidFile))
	if live := strings.TrimSpace(rt.MustRun(t, "pidof magitrickled")); live != pid1 {
		t.Errorf("pid file %q != running pid %q", pid1, live)
	}
	rt.MustRun(t, "test -S "+sockFile)

	rt.MustRun(t, initd+" restart")
	// procd starts and stops instances asynchronously, so the new process shows up a moment after the command returns.
	WaitFor(t, 15*time.Second, "restarted daemon", func() bool {
		out, _ := rt.Run("cat " + pidFile)
		if pid := strings.TrimSpace(out); pid == "" || pid == pid1 {
			return false
		}
		c, _, err := api.Do("GET", "/groups", nil)
		return err == nil && c == 200
	})

	rt.MustRun(t, initd+" stop")
	WaitFor(t, 20*time.Second, "daemon to stop", func() bool { return !running(t) })
	for _, path := range []string{pidFile, sockFile} {
		if _, err := rt.Run("test -e " + path); err == nil {
			t.Errorf("%s left after stop", path)
		}
	}
}

func TestSecondInstanceRefused(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	out, err := rt.Run(daemonBin)
	if err == nil {
		t.Fatalf("second instance started:\n%s", out)
	}
	if !strings.Contains(stripANSI(out), "already running") {
		t.Errorf("unexpected message: %s", out)
	}
	// The first instance must stay healthy and keep its pid file.
	if d.Exited() {
		t.Fatal("first daemon died")
	}
	if got := strings.TrimSpace(rt.MustRun(t, "cat "+pidFile)); got == "" {
		t.Error("pid file removed by refused second instance")
	}
}

func TestStalePIDFileIsIgnored(t *testing.T) {
	StopAll(t)
	// PID of a live process that is not magitrickled.
	rt.MustRun(t, "echo 1 > "+pidFile)
	StartDaemon(t, DaemonConfig{})
	if got := strings.TrimSpace(rt.MustRun(t, "cat "+pidFile)); got == "1" {
		t.Error("pid file was not rewritten")
	}
}

// The PID file is on the USB drive and survives a power cut; after the boot the daemon may get the PID written there.
func TestStalePIDFileWithOwnPIDIsIgnored(t *testing.T) {
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	t.Cleanup(func() { StopAll(t) })
	rt.MustRun(t, "sh -c 'echo -n $$ > "+pidFile+"; exec "+daemonBin+"' > /opt/tmp/own-pid.log 2>&1 &")
	WaitFor(t, 15*time.Second, "API", func() bool {
		c, _, err := api.Do("GET", "/groups", nil)
		return err == nil && c == 200
	})
}

// opkg replaces the binary of a running daemon; the new one must still see that the old one is running.
func TestSecondInstanceRefusedAfterBinaryReplaced(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	rt.MustRun(t, "cp "+daemonBin+" "+daemonBin+".new && mv "+daemonBin+".new "+daemonBin)
	out, err := rt.Run(daemonBin)
	if err == nil || !strings.Contains(stripANSI(out), "already running") {
		t.Fatalf("second instance was not refused: %v\n%s", err, out)
	}
	if d.Exited() {
		t.Fatal("first daemon died")
	}
	rt.MustRun(t, "test -s "+pidFile)
}

func TestSimultaneousStartLeavesOneInstance(t *testing.T) {
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	t.Cleanup(func() { StopAll(t) })
	for i := 0; i < 3; i++ {
		// Only this round may contribute refusals. Keep the launch order to
		// match each PID with its own log.
		started := strings.Fields(rt.MustRun(t, "rm -f /opt/tmp/start[123].log && for n in 1 2 3; do "+daemonBin+" > /opt/tmp/start$n.log 2>&1 & echo $!; done"))
		if len(started) != 3 {
			t.Fatalf("expected three launches, got %v", started)
		}
		// Logging a refusal precedes process exit. Check both in one deadline.
		WaitFor(t, 20*time.Second, "two refusals and one running PID matching the PID file", func() bool {
			out, err := rt.Run("grep -hc 'already running' /opt/tmp/start[123].log && pidof magitrickled && cat " + pidFile)
			fields := strings.Fields(out)
			// Three log counts, exactly one running PID and the PID file.
			if err != nil || len(fields) != 5 || fields[3] != fields[4] {
				return false
			}
			counts := fields[:3]
			winner := slices.Index(counts, "0")
			slices.Sort(counts)
			return slices.Equal(counts, []string{"0", "1", "1"}) && fields[3] == started[winner]
		})
		StopAll(t)
	}
}
