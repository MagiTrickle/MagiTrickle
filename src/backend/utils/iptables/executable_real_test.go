//go:build unix

package iptables

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRealIPTablesSaveAndRestore(t *testing.T) {
	dir := t.TempDir()
	restoreLog := filepath.Join(dir, "restore.log")
	failFlag := filepath.Join(dir, "fail")

	writeBin := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	saveScript := "if [ -e " + failFlag + " ]; then echo 'save boom' >&2; exit 1; fi\nprintf '*filter\\n:FORWARD ACCEPT [0:0]\\nCOMMIT\\n'\n"
	restoreScript := "if [ -e " + failFlag + " ]; then echo 'restore boom' >&2; exit 1; fi\n{ echo \"$@\"; cat; } > " + restoreLog + "\n"

	writeBin("iptables-save", saveScript)
	writeBin("iptables-restore", restoreScript)
	writeBin("ip6tables-save", saveScript)
	writeBin("ip6tables-restore", restoreScript)

	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	v4 := NewRealIPTables()
	v6 := NewRealIP6Tables()
	if v4.Proto() != ProtocolIPv4 || v6.Proto() != ProtocolIPv6 {
		t.Fatalf("Proto = (%v, %v)", v4.Proto(), v6.Proto())
	}

	for _, exe := range []*realIPTables{v4, v6} {
		out, err := exe.Save()
		if err != nil || !strings.Contains(string(out), "*filter") {
			t.Fatalf("Save(%v) = (%q, %v)", exe.Proto(), out, err)
		}
		if err := exe.Restore([]byte("*filter\nCOMMIT\n")); err != nil {
			t.Fatalf("Restore(%v) = %v", exe.Proto(), err)
		}
		logged, _ := os.ReadFile(restoreLog)
		if !strings.Contains(string(logged), "--noflush") || !strings.Contains(string(logged), "*filter") {
			t.Fatalf("restore received %q", logged)
		}
	}

	// Failure paths propagate stderr context.
	if err := os.WriteFile(failFlag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := v4.Save(); err == nil || !strings.Contains(err.Error(), "save boom") {
		t.Fatalf("failing Save = %v", err)
	}
	if err := v4.Restore([]byte("*filter\nCOMMIT\n")); err == nil || !strings.Contains(err.Error(), "restore boom") {
		t.Fatalf("failing Restore = %v", err)
	}
}
