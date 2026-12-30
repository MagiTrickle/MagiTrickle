package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type fakeDaemonApp struct {
	startFn  func(context.Context) error
	reloadFn func() error
}

func (f *fakeDaemonApp) Start(ctx context.Context) error { return f.startFn(ctx) }
func (f *fakeDaemonApp) LoadConfig() error {
	if f.reloadFn != nil {
		return f.reloadFn()
	}
	return nil
}

func TestRunLifecycleSignalsAndErrors(t *testing.T) {
	t.Run("SIGHUP reload (ok and err) then SIGTERM clean exit", func(t *testing.T) {
		pidPath := filepath.Join(t.TempDir(), "mt.pid")
		sigCh := make(chan os.Signal, 4)
		started := make(chan struct{})
		var reloads atomic.Int32

		app := &fakeDaemonApp{
			startFn: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return nil
			},
			reloadFn: func() error {
				if reloads.Add(1) == 2 {
					return errors.New("bad yaml")
				}
				return nil
			},
		}

		done := make(chan int, 1)
		go func() {
			done <- run(sigCh, pidPath, func() (daemonApp, error) { return app, nil })
		}()
		<-started

		sigCh <- syscall.SIGHUP
		sigCh <- syscall.SIGHUP
		deadline := time.Now().Add(time.Second)
		for reloads.Load() < 2 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if reloads.Load() != 2 {
			t.Fatalf("reloads = %d, want 2", reloads.Load())
		}

		sigCh <- syscall.SIGTERM
		if code := <-done; code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("PID file not removed on clean exit: %v", err)
		}
	})

	t.Run("already running returns 1 without disturbing lock", func(t *testing.T) {
		pidPath := filepath.Join(t.TempDir(), "mt.pid")
		pf, err := acquirePIDFile(pidPath)
		if err != nil {
			t.Fatal(err)
		}
		defer pf.release()

		code := run(make(chan os.Signal), pidPath, func() (daemonApp, error) {
			t.Fatal("newApp should not be called when already running")
			return nil, nil
		})
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
	})

	t.Run("unwritable PID path returns 1", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		_ = os.WriteFile(blocker, []byte("x"), 0o600)
		code := run(make(chan os.Signal), filepath.Join(blocker, "mt.pid"), func() (daemonApp, error) {
			return nil, nil
		})
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
	})

	t.Run("newApp error returns 1 and releases PID file", func(t *testing.T) {
		pidPath := filepath.Join(t.TempDir(), "mt.pid")
		code := run(make(chan os.Signal), pidPath, func() (daemonApp, error) {
			return nil, errors.New("config failed")
		})
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("PID file left after newApp failure: %v", err)
		}
	})

	t.Run("Start error returns 1 and releases PID file", func(t *testing.T) {
		pidPath := filepath.Join(t.TempDir(), "mt.pid")
		code := run(make(chan os.Signal), pidPath, func() (daemonApp, error) {
			return &fakeDaemonApp{
				startFn: func(context.Context) error { return errors.New("start failed") },
			}, nil
		})
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("PID file left after Start failure: %v", err)
		}
	})
}

func TestConfigureGCWith(t *testing.T) {
	t.Run("sysinfo error is ignored", func(t *testing.T) {
		called := false
		configureGCWith(
			func(*unix.Sysinfo_t) error { return errors.New("enosys") },
			func(int) int { called = true; return 100 },
			func(int64) int64 { called = true; return 0 },
		)
		if called {
			t.Error("GC setters called despite sysinfo error")
		}
	})

	t.Run("high RAM leaves defaults untouched", func(t *testing.T) {
		called := false
		configureGCWith(
			func(i *unix.Sysinfo_t) error { i.Totalram = 512 * mib; i.Unit = 1; return nil },
			func(int) int { called = true; return 100 },
			func(int64) int64 { called = true; return 0 },
		)
		if called {
			t.Error("GC setters called on >256 MiB system")
		}
	})

	t.Run("low RAM applies limits unless env overrides", func(t *testing.T) {
		t.Setenv("GOGC", "")
		t.Setenv("GOMEMLIMIT", "")
		var gotGC int
		var gotLimit int64
		configureGCWith(
			func(i *unix.Sysinfo_t) error { i.Totalram = 128 * mib; i.Unit = 1; return nil },
			func(v int) int { gotGC = v; return 100 },
			func(v int64) int64 { gotLimit = v; return 0 },
		)
		if gotGC != lowRAMGCPercent || gotLimit != (128*mib)/3 {
			t.Fatalf("got (%d, %d), want (%d, %d)", gotGC, gotLimit, lowRAMGCPercent, (128*mib)/3)
		}

		// Env overrides suppress both setters.
		t.Setenv("GOGC", "100")
		t.Setenv("GOMEMLIMIT", "64MiB")
		gotGC, gotLimit = 0, 0
		configureGCWith(
			func(i *unix.Sysinfo_t) error { i.Totalram = 128 * mib; i.Unit = 1; return nil },
			func(v int) int { gotGC = v; return 100 },
			func(v int64) int64 { gotLimit = v; return 0 },
		)
		if gotGC != 0 || gotLimit != 0 {
			t.Fatalf("env overrides ignored: got (%d, %d)", gotGC, gotLimit)
		}
	})
}

func TestNewLogWriterNonTTYAndCharDevice(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, ok := newLogWriter(f).(*plainLogWriter); !ok {
		t.Errorf("newLogWriter(regular file) = %T, want *plainLogWriter", newLogWriter(f))
	}
	if devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		defer devNull.Close()
		if _, ok := newLogWriter(devNull).(*plainLogWriter); ok {
			t.Errorf("newLogWriter(%s) returned *plainLogWriter, want ConsoleWriter", os.DevNull)
		}
	}
}
