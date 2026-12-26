package e2e

import (
	"strings"
	"testing"
	"time"
)

// Mode auto picks NFQUEUE where the kernel has it and falls back to the DNS proxy otherwise.
func TestDNSModeAuto(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{Mode: "auto"})
	nat, mangle := rt.MustRun(t, "iptables -t nat -S"), rt.MustRun(t, "iptables -t mangle -S")
	if nfqueueSupported {
		d.WaitLog(`intercepting DNS responses with NFQUEUE`, 5*time.Second)
		if !strings.Contains(mangle, "-A POSTROUTING -j MT_DNSQ") {
			t.Errorf("no jump to the queue chain:\n%s", mangle)
		}
		if strings.Contains(nat, "MT_DNSOR") {
			t.Errorf("port 53 remapped although NFQUEUE is used:\n%s", nat)
		}
		return
	}
	d.WaitLog(`NFQUEUE is not available, falling back to the DNS proxy`, 5*time.Second)
	d.WaitLog(`intercepting DNS with the DNS proxy`, 5*time.Second)
	if !strings.Contains(nat, "MT_DNSOR") {
		t.Errorf("port 53 is not remapped to the proxy:\n%s", nat)
	}
	if strings.Contains(mangle, "MT_DNSQ") {
		t.Errorf("NFQUEUE rules left after the fallback:\n%s", mangle)
	}
}

// Mode nfqueue never falls back: without kernel support the daemon refuses to start and leaves nothing behind.
func TestDNSModeNFQueue(t *testing.T) {
	if nfqueueSupported {
		d := StartDaemon(t, DaemonConfig{Mode: "nfqueue"})
		d.WaitLog(`intercepting DNS responses with NFQUEUE`, 5*time.Second)
		return
	}
	StopAll(t)
	rt.MustPut(t, configPath, []byte(DaemonConfig{Mode: "nfqueue"}.YAML()), 0o644)
	p, err := rt.Spawn("magitrickled", daemonBin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !p.Exited() {
			_ = p.Stop(15 * time.Second)
		}
		StopAll(t)
	})
	WaitFor(t, 20*time.Second, "daemon to exit", p.Exited)
	if out := stripANSI(p.Log.String()); !strings.Contains(out, "failed to start NFQUEUE DNS interception") {
		t.Errorf("unexpected output:\n%s", out)
	}
	tools := []string{"iptables"}
	if ipv6Supported {
		tools = append(tools, "ip6tables")
	}
	for _, tool := range tools {
		if out := rt.MustRun(t, tool+"-save"); strings.Contains(out, "MT_") {
			t.Errorf("%s rules left after the failed start:\n%s", tool, out)
		}
	}
}
