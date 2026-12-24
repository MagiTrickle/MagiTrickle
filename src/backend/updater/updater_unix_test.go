//go:build unix

package updater

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStatusTracksExternalLock(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{lockDir: dir, state: Status{Stage: "idle"}}

	st, err := m.Status()
	if err != nil || st.Stage != "idle" {
		t.Fatalf("initial Status() = %+v, %v; want idle", st, err)
	}

	lockFile, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		t.Fatal(err)
	}

	st, err = m.Status()
	if err != nil || st.Stage != "installing" || !st.External {
		lockFile.Close()
		t.Fatalf("locked Status() = %+v, %v; want external installing", st, err)
	}

	lockFile.Close()
	st, err = m.Status()
	if err != nil || st.Stage != "idle" {
		t.Fatalf("unlocked Status() = %+v, %v; want idle", st, err)
	}
}
