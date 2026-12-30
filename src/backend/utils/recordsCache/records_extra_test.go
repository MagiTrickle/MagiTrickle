package recordsCache

import (
	"context"
	"encoding/gob"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStartCleanupAndSaveLoadEdgeCases(t *testing.T) {
	// StartCleanup cleans expired entries on tick and stops on cancel.
	r, advance := newWithClock()
	r.AddAddress("exp.test", []byte{1, 2, 3, 4}, 1)
	advance(2 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	r.StartCleanup(ctx, 2*time.Millisecond)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(r.ListKnownDomains()) == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	if len(r.ListKnownDomains()) != 0 {
		t.Fatal("StartCleanup did not purge expired entry")
	}

	// SaveFile to missing directory fails.
	if err := r.SaveFile(filepath.Join(t.TempDir(), "no-such-dir", "cache.gob")); err == nil {
		t.Fatal("SaveFile to missing dir succeeded")
	}

	// LoadFile on missing file and corrupt gob fails.
	if _, err := r.LoadFile(filepath.Join(t.TempDir(), "missing.gob")); err == nil {
		t.Fatal("LoadFile missing file succeeded")
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.gob")
	_ = os.WriteFile(corrupt, []byte("not-a-gob"), 0o600)
	if _, err := r.LoadFile(corrupt); err == nil {
		t.Fatal("LoadFile corrupt gob succeeded")
	}

	// LoadFile filtering & merging: invalid IP len, self-alias, expired, and deadline upsert/keep.
	now := time.Now()
	snap := cacheSnapshot{
		Addresses: map[string][]cacheAddress{
			"Example.COM": {
				{IP: net.IP{1, 2}, Deadline: now.Add(time.Minute)},                  // invalid IP len -> skipped
				{IP: net.IPv4(1, 2, 3, 4).To4(), Deadline: now.Add(-time.Second)},   // expired -> skipped
				{IP: net.IPv4(1, 2, 3, 4).To4(), Deadline: now.Add(2 * time.Minute)},
				{IP: net.IPv4(1, 2, 3, 4).To4(), Deadline: now.Add(time.Minute)},    // shorter -> ignored
				{IP: net.IPv4(1, 2, 3, 4).To4(), Deadline: now.Add(5 * time.Minute)}, // longer -> updates
			},
		},
		Aliases: map[string]cacheAlias{
			"self.com":  {Alias: "SELF.COM", Deadline: now.Add(time.Minute)},
			"old.com":   {Alias: "target1.com", Deadline: now.Add(time.Minute)},
			"fresh.com": {Alias: "target2.com", Deadline: now.Add(5 * time.Minute)},
		},
	}
	snapPath := filepath.Join(t.TempDir(), "snap.gob")
	f, err := os.Create(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := gob.NewEncoder(f).Encode(&snap); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	dst := New()
	// Pre-populate old.com with a LONGER deadline (must not be downgraded) and fresh.com with a SHORTER deadline (must be replaced).
	dst.AddAlias("old.com", "keep.com", 600)
	dst.AddAlias("fresh.com", "oldtarget.com", 10)
	n, err := dst.LoadFile(snapPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if n != 4 { // 3 valid addr entries processed + 1 upgraded alias
		t.Fatalf("loaded = %d, want 4", n)
	}
	if got := dst.GetAliases("keep.com"); len(got) != 2 {
		t.Fatalf("old.com alias was unexpectedly downgraded: %v", got)
	}
	if got := dst.GetAliases("target2.com"); len(got) != 2 {
		t.Fatalf("fresh.com alias was not upgraded: %v", got)
	}
	if got := dst.GetAliases("oldtarget.com"); len(got) != 1 {
		t.Fatalf("old reverse alias was not removed: %v", got)
	}

	// GetTargets with expired first/second alias and 3-node cycle.
	rc, adv := newWithClock()
	rc.AddAddress("a.com", []byte{1, 1, 1, 1}, 60)
	rc.AddAlias("a.com", "b.com", 1)
	adv(2 * time.Second)
	if got := rc.GetTargets("a.com"); got != nil {
		t.Fatalf("expired first hop GetTargets = %v, want nil", got)
	}
	rc.AddAlias("a.com", "b.com", 60)
	rc.AddAlias("b.com", "c.com", 60)
	rc.AddAlias("c.com", "d.com", 60)
	rc.AddAlias("d.com", "b.com", 60) // 3-node cycle b -> c -> d -> b
	if got := rc.GetTargets("a.com"); len(got) != 3 {
		t.Fatalf("3-node cycle GetTargets = %v, want 3 targets", got)
	}
	// GetTargets on domain without addresses returns nil.
	if got := rc.GetTargets("b.com"); got != nil {
		t.Fatalf("GetTargets without addresses = %v, want nil", got)
	}
	// GetAliases diamond/cycle deduplicates already-seen pointing domains.
	rc.AddAlias("x.com", "y.com", 60)
	rc.AddAlias("y.com", "x.com", 60)
	if got := rc.GetAliases("x.com"); len(got) != 2 {
		t.Fatalf("cyclic GetAliases = %v, want 2", got)
	}
	// SaveFile rename fails when destination is a directory.
	dirTarget := filepath.Join(t.TempDir(), "existing-dir")
	if err := os.MkdirAll(dirTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rc.SaveFile(dirTarget); err == nil {
		t.Fatal("SaveFile over directory succeeded")
	}
}
