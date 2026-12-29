//go:build testing

package netfilterTools

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestKernelHasDSCPMatch(t *testing.T) {
	dir := t.TempDir()
	mods := filepath.Join(dir, "modules")
	matches := filepath.Join(dir, "matches")

	if err := os.WriteFile(mods, []byte("xt_NFQUEUE 4096 0 - Live 0x0\nxt_dscp 4096 0 - Live 0x0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !kernelHasDSCPMatch(mods, filepath.Join(dir, "missing")) {
		t.Error("expected xt_dscp in /proc/modules to match")
	}

	if err := os.WriteFile(mods, []byte("xt_dscp_other 4096 0 - Live 0x0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if kernelHasDSCPMatch(mods, filepath.Join(dir, "missing")) {
		t.Error("prefix match without space must not match xt_dscp")
	}

	if err := os.WriteFile(matches, []byte("conntrack\ndscp\nset\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !kernelHasDSCPMatch(mods, matches) {
		t.Error("expected dscp in ip_tables_matches to match")
	}
}

func TestLoadKernelModule(t *testing.T) {
	var loaded []string
	ok := loadKernelModule(
		[]string{"/missing/xt_dscp.ko", "/lib/modules/4.9-ndm-6/xt_dscp.ko"},
		func(path string) ([]byte, error) {
			if path == "/missing/xt_dscp.ko" {
				return nil, os.ErrNotExist
			}
			return []byte("elf"), nil
		},
		func(data []byte, params string) error {
			loaded = append(loaded, string(data)+":"+params)
			return nil
		},
	)
	if !ok || len(loaded) != 1 || loaded[0] != "elf:" {
		t.Fatalf("loadKernelModule = (%v, %v), want (true, [elf:])", ok, loaded)
	}

	// EEXIST means another caller loaded the module concurrently.
	if !loadKernelModule(
		[]string{"/lib/modules/4.9-ndm-6/xt_dscp.ko"},
		func(string) ([]byte, error) { return []byte("elf"), nil },
		func([]byte, string) error { return unix.EEXIST },
	) {
		t.Fatal("expected EEXIST to be treated as loaded")
	}

	// Other errors return false.
	if loadKernelModule(
		[]string{"/lib/modules/4.9-ndm-6/xt_dscp.ko"},
		func(string) ([]byte, error) { return []byte("elf"), nil },
		func([]byte, string) error { return errors.New("denied") },
	) {
		t.Fatal("expected unexpected init_module error to return false")
	}
}
