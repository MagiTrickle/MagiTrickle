package e2e

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestWebUILiveSmoke drives the real packaged WebUI in headless Chromium against the live emulated router:
// login (/etc/shadow) -> create group + rule -> save -> reload -> live SSE DNS journal -> kernel ipset.
func TestWebUILiveSmoke(t *testing.T) {
	if os.Getenv("E2E_WEBUI_SMOKE") == "" {
		t.Skip("E2E_WEBUI_SMOKE is not set")
	}
	bunPath, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun not found in PATH")
	}

	const (
		groupName = "WebUI Smoke"
		domain    = "webui-smoke.test"
		addr      = "203.0.113.77"
	)

	StartDaemonRaw(t, authedConfig())
	SetZone(t, ZoneRecord{Name: domain, Type: "A", Value: addr})

	cmd := exec.Command(bunPath, "./webui_smoke.mjs")
	cmd.Env = append(os.Environ(),
		"BASE_URL=http://127.0.0.1:8081",
		"LOGIN="+sshUser,
		"PASSWORD="+sshPass,
		"GROUP_NAME="+groupName,
		"DOMAIN="+domain,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	readyCh := make(chan bool, 1)
	var outBuf LogBuf
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			_, _ = outBuf.Write([]byte(line + "\n"))
			if line == "READY_FOR_DNS" {
				readyCh <- true
			}
		}
		close(readyCh)
	}()

	select {
	case ok := <-readyCh:
		if !ok {
			_ = cmd.Wait()
			t.Fatalf("webui_smoke.mjs exited before READY_FOR_DNS\nstdout:\n%s\nstderr:\n%s", outBuf.String(), stderr.String())
		}
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("timed out waiting for webui_smoke.mjs READY_FOR_DNS\nstdout:\n%s\nstderr:\n%s", outBuf.String(), stderr.String())
	}

	if got := query(t, domain, "A"); len(got) != 1 || got[0] != addr {
		t.Fatalf("DNS query %s = %v, want [%s]", domain, got, addr)
	}

	if err := cmd.Wait(); err != nil {
		t.Fatalf("webui_smoke.mjs failed: %v\nstdout:\n%s\nstderr:\n%s", err, outBuf.String(), stderr.String())
	}

	// Confirm the browser's save persisted to disk and the DNS query populated the real kernel ipset.
	rules := rt.MustRun(t, "cat "+rulesPath)
	for _, want := range []string{groupName, domain} {
		if !strings.Contains(rules, want) {
			t.Errorf("saved rules missing %q:\n%s", want, rules)
		}
	}
	WaitFor(t, 5*time.Second, "ipset member "+addr, func() bool {
		out, err := rt.Run("ipset list | grep -F " + shq(addr))
		return err == nil && strings.Contains(out, addr)
	})
}
