package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPIDFileRefusesSecondInstance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magitrickle.pid")
	first, err := acquirePIDFile(path)
	if err != nil {
		t.Fatal(err)
	}

	_, err = acquirePIDFile(path)
	var running *alreadyRunningError
	if !errors.As(err, &running) || running.pid != strconv.Itoa(os.Getpid()) {
		t.Fatalf("second instance: %v, want a refusal naming PID %d", err, os.Getpid())
	}
	if data, _ := os.ReadFile(path); string(data) != strconv.Itoa(os.Getpid()) {
		t.Errorf("refused instance changed the file: %q", data)
	}

	first.release()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file left after release: %v", err)
	}
	next, err := acquirePIDFile(path)
	if err != nil {
		t.Fatalf("start after release: %v", err)
	}
	next.release()
}

// A file left by a crash blocks nothing, whatever PID is there, even a live one or our own.
func TestPIDFileIgnoresStaleContent(t *testing.T) {
	for _, stale := range []string{strconv.Itoa(os.Getpid()), "1", "1234567890", "garbage", ""} {
		path := filepath.Join(t.TempDir(), "magitrickle.pid")
		if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := acquirePIDFile(path)
		if err != nil {
			t.Errorf("stale content %q: %v", stale, err)
			continue
		}
		if data, _ := os.ReadFile(path); string(data) != strconv.Itoa(os.Getpid()) {
			t.Errorf("stale content %q: file has %q", stale, data)
		}
		p.release()
	}
}

// release removes the file, so a starting instance may lock the one that is already gone.
func TestPIDFileHasOneOwnerAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magitrickle.pid")
	var owners, acquired atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				p, err := acquirePIDFile(path)
				if err != nil {
					var running *alreadyRunningError
					if !errors.As(err, &running) {
						t.Error(err)
					}
					continue
				}
				if n := owners.Add(1); n != 1 {
					t.Errorf("%d owners at once", n)
				}
				acquired.Add(1)
				owners.Add(-1)
				p.release()
			}
		}()
	}
	wg.Wait()
	if acquired.Load() == 0 {
		t.Error("nobody acquired the file")
	}
}
