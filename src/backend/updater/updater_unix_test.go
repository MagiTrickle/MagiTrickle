//go:build unix

package updater

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"magitrickle/constant"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func boolPtr(v bool) *bool { return &v }

func writeExecScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func withBuildVars(t *testing.T, version, target, rev string) {
	t.Helper()
	oldV, oldT, oldR := constant.Version, constant.BuildTarget, constant.PackageRevision
	constant.Version, constant.BuildTarget, constant.PackageRevision = version, target, rev
	t.Cleanup(func() {
		constant.Version, constant.BuildTarget, constant.PackageRevision = oldV, oldT, oldR
	})
}

func makePreparedManager(t *testing.T, isAPK bool, transport http.RoundTripper) (*Manager, string, string) {
	t.Helper()
	binDir := t.TempDir()
	logFile := filepath.Join(binDir, "install.log")
	fakeManager := writeExecScript(t, binDir, "pkgmgr", "#!/bin/sh\necho \"$@\" > "+logFile+"\n")
	fakeInit := writeExecScript(t, binDir, "initscript", "#!/bin/sh\nexit 0\n")

	ext := "ipk"
	if isAPK {
		ext = "apk"
	}
	suffix := "openwrt_aarch64_cortex-a53." + ext
	m := &Manager{
		lockDir:   t.TempDir(),
		state:     Status{Stage: "idle"},
		transport: transport,
		geteuid:   func() int { return 0 },
		shellPath: "/bin/sh",
		initPath:  fakeInit,
		detect: func(target string) (string, string, bool, bool) {
			if target == "" {
				return "", "", false, false
			}
			return suffix, fakeManager, isAPK, true
		},
	}
	return m, suffix, logFile
}

func httpResp(status int, body []byte, headers map[string]string) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
}

func makeTestReleasePayload(t *testing.T, tag string, id int64, assetName string, pkgBytes []byte, overrideDigest string) []byte {
	t.Helper()
	sum := sha256.Sum256(pkgBytes)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if overrideDigest != "" {
		digest = overrideDigest
	}
	b, err := json.Marshal([]map[string]any{{
		"id":           id,
		"tag_name":     tag,
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets": []map[string]any{{
			"name":                 assetName,
			"browser_download_url": ReleaseWeb + "/download/" + tag + "/" + assetName,
			"state":                "uploaded",
			"size":                 len(pkgBytes),
			"digest":               digest,
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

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

	// Internal job status is returned while locked.
	m.state = Status{Stage: "downloading", JobID: "job1"}
	st, err = m.Status()
	if err != nil || st.Stage != "downloading" || st.JobID != "job1" {
		lockFile.Close()
		t.Fatalf("locked internal Status() = %+v, %v", st, err)
	}

	lockFile.Close()
	// Failed/completed job remains visible after unlock; installing resets to idle.
	m.state = Status{Stage: "failed", JobID: "job1", Error: "boom"}
	st, err = m.Status()
	if err != nil || st.Stage != "failed" || st.Error != "boom" {
		t.Fatalf("unlocked failed Status() = %+v, %v", st, err)
	}
	m.state = Status{Stage: "installing", JobID: "job1"}
	st, err = m.Status()
	if err != nil || st.Stage != "idle" {
		t.Fatalf("unlocked installing Status() = %+v, %v; want idle", st, err)
	}
}

func TestManagerInfoAndCapability(t *testing.T) {
	mNew := New()
	if mNew.state.Stage != "idle" {
		t.Fatalf("New() stage = %q, want idle", mNew.state.Stage)
	}

	withBuildVars(t, "0.9.3", "", "2")
	m, _, _ := makePreparedManager(t, false, nil)

	// Unsupported target
	info := m.Info()
	if info.CanInstall || info.Reason != "Unsupported build target" || info.InstalledRevision != 2 {
		t.Fatalf("unsupported target Info() = %+v", info)
	}

	// Unknown version
	constant.BuildTarget = "aarch64"
	constant.Version = "unattached"
	info = m.Info()
	if info.CanInstall || info.Reason != "Unknown installed version" {
		t.Fatalf("unknown version Info() = %+v", info)
	}

	// Non-root euid -> Installer unavailable
	constant.Version = "0.9.3"
	m.geteuid = func() int { return 1000 }
	info = m.Info()
	if info.CanInstall || info.Reason != "Installer unavailable" {
		t.Fatalf("non-root Info() = %+v", info)
	}

	// Capable
	m.geteuid = func() int { return 0 }
	info = m.Info()
	if !info.CanInstall || info.Reason != "" || info.InstalledVersion != "0.9.3" {
		t.Fatalf("capable Info() = %+v", info)
	}
}

func TestStartInstallValidationAndErrors(t *testing.T) {
	withBuildVars(t, "0.9.3", "aarch64", "1")
	m, _, _ := makePreparedManager(t, false, nil)

	// Incapable -> 403
	m.geteuid = func() int { return 1000 }
	if _, code, _ := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, nil); code != http.StatusForbidden {
		t.Fatalf("incapable code = %d, want 403", code)
	}
	m.geteuid = func() int { return 0 }

	// Invalid request fields -> 400
	for _, req := range []InstallRequest{
		{Tag: "0.9.4", ReleaseID: 1, Preview: nil},
		{Tag: "0.9.4", ReleaseID: 0, Preview: boolPtr(false)},
		{Tag: "0.9.3", ReleaseID: 1, Preview: boolPtr(false)},
		{Tag: "../evil", ReleaseID: 1, Preview: boolPtr(false)},
	} {
		if _, code, _ := m.StartInstall(req, nil); code != http.StatusBadRequest {
			t.Errorf("StartInstall(%+v) code = %d, want 400", req, code)
		}
	}

	// External lock held -> 409 Conflict
	lockFile, err := os.OpenFile(filepath.Join(m.lockDir, "lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		t.Fatal(err)
	}
	if _, code, _ := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, nil); code != http.StatusConflict {
		lockFile.Close()
		t.Fatalf("busy lock code = %d, want 409", code)
	}
	lockFile.Close()

	// saveConfig error -> 500
	if _, code, _ := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, func() error {
		return errors.New("disk full")
	}); code != http.StatusInternalServerError {
		t.Fatalf("saveConfig fail code = %d, want 500", code)
	}
}

func TestStartInstallRunPrepareFailures(t *testing.T) {
	withBuildVars(t, "0.9.3", "aarch64", "1")
	pkgBytes := []byte("fake-package-content")

	cases := []struct {
		name      string
		transport func(suffix string) http.RoundTripper
		wantErr   string
	}{
		{
			name: "github network error",
			transport: func(string) http.RoundTripper {
				return roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("network down")
				})
			},
			wantErr: "Cannot contact GitHub; try again later",
		},
		{
			name: "github non-200 status",
			transport: func(string) http.RoundTripper {
				return roundTripFunc(func(*http.Request) (*http.Response, error) {
					return httpResp(http.StatusBadGateway, nil, nil), nil
				})
			},
			wantErr: "Cannot contact GitHub; try again later",
		},
		{
			name: "resolve fails on changed release",
			transport: func(string) http.RoundTripper {
				return roundTripFunc(func(*http.Request) (*http.Response, error) {
					return httpResp(http.StatusOK, []byte("[]"), nil), nil
				})
			},
			wantErr: "Release changed; check again",
		},
		{
			name: "redirect to disallowed host is blocked",
			transport: func(suffix string) http.RoundTripper {
				asset := "magitrickle_0.9.4-1_" + suffix
				meta := makeTestReleasePayload(t, "0.9.4", 42, asset, pkgBytes, "")
				return roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "api.github.com" {
						return httpResp(http.StatusOK, meta, nil), nil
					}
					return httpResp(http.StatusFound, nil, map[string]string{"Location": "https://evil.example/pkg.ipk"}), nil
				})
			},
			wantErr: "Package download failed",
		},
		{
			name: "too many redirects fails",
			transport: func(suffix string) http.RoundTripper {
				asset := "magitrickle_0.9.4-1_" + suffix
				meta := makeTestReleasePayload(t, "0.9.4", 42, asset, pkgBytes, "")
				return roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "api.github.com" {
						return httpResp(http.StatusOK, meta, nil), nil
					}
					return httpResp(http.StatusFound, nil, map[string]string{"Location": "https://objects.githubusercontent.com/loop"}), nil
				})
			},
			wantErr: "Package download failed",
		},
		{
			name: "checksum mismatch",
			transport: func(suffix string) http.RoundTripper {
				asset := "magitrickle_0.9.4-1_" + suffix
				meta := makeTestReleasePayload(t, "0.9.4", 42, asset, pkgBytes, "sha256:"+strings.Repeat("0", 64))
				return roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "api.github.com" {
						return httpResp(http.StatusOK, meta, nil), nil
					}
					return httpResp(http.StatusOK, pkgBytes, nil), nil
				})
			},
			wantErr: "Package checksum mismatch",
		},
		{
			name: "size mismatch",
			transport: func(suffix string) http.RoundTripper {
				asset := "magitrickle_0.9.4-1_" + suffix
				meta := makeTestReleasePayload(t, "0.9.4", 42, asset, pkgBytes, "")
				return roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "api.github.com" {
						return httpResp(http.StatusOK, meta, nil), nil
					}
					return httpResp(http.StatusOK, []byte("short"), nil), nil
				})
			},
			wantErr: "Package checksum mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, suffix, _ := makePreparedManager(t, false, nil)
			m.transport = tc.transport(suffix)

			st, code, errMsg := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 42, Preview: boolPtr(false)}, nil)
			if code != http.StatusAccepted || errMsg != "" || st.Stage != "queued" {
				t.Fatalf("StartInstall = (%+v, %d, %q)", st, code, errMsg)
			}
			m.wg.Wait()
			got, err := m.Status()
			if err != nil {
				t.Fatal(err)
			}
			if got.Stage != "failed" || got.Error != tc.wantErr {
				t.Fatalf("final status = %+v, want failed/%q", got, tc.wantErr)
			}
		})
	}
}

func TestStartInstallSuccessAndShutdown(t *testing.T) {
	withBuildVars(t, "0.9.3", "aarch64", "1")
	pkgBytes := []byte("real-package-payload-12345")

	for _, isAPK := range []bool{false, true} {
		name := "ipk"
		if isAPK {
			name = "apk"
		}
		t.Run(name, func(t *testing.T) {
			m, suffix, logFile := makePreparedManager(t, isAPK, nil)
			asset := "magitrickle_0.9.4-1_" + suffix
			if isAPK {
				asset = "magitrickle_0.9.4-r1_" + suffix
			}
			meta := makeTestReleasePayload(t, "0.9.4", 77, asset, pkgBytes, "")
			m.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.github.com" {
					return httpResp(http.StatusOK, meta, nil), nil
				}
				if r.URL.Host == "github.com" {
					// Redirect once to allowed GitHub CDN host.
					return httpResp(http.StatusFound, nil, map[string]string{
						"Location": "https://objects.githubusercontent.com/pkg",
					}), nil
				}
				return httpResp(http.StatusOK, pkgBytes, nil), nil
			})

			st, code, errMsg := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 77, Preview: boolPtr(false)}, func() error { return nil })
			if code != http.StatusAccepted || errMsg != "" || st.JobID == "" {
				t.Fatalf("StartInstall = (%+v, %d, %q)", st, code, errMsg)
			}
			m.wg.Wait()

			m.mu.Lock()
			finalStage := m.state.Stage
			finalErr := m.state.Error
			m.mu.Unlock()
			if finalStage != "installing" || finalErr != "" {
				t.Fatalf("stage=%q err=%q, want installing/empty", finalStage, finalErr)
			}

			// Wait briefly for the detached shell script to finish writing install.log.
			deadline := time.Now().Add(2 * time.Second)
			var logged string
			for time.Now().Before(deadline) {
				if b, err := os.ReadFile(logFile); err == nil && len(b) > 0 {
					logged = string(b)
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if isAPK && !strings.Contains(logged, "add --allow-untrusted") {
				t.Fatalf("apk installer args = %q", logged)
			}
			if !isAPK && !strings.Contains(logged, "install ") {
				t.Fatalf("opkg installer args = %q", logged)
			}
		})
	}

	// Shutdown cancels an in-flight download cleanly.
	t.Run("shutdown cancels preparation", func(t *testing.T) {
		started := make(chan struct{})
		m, _, _ := makePreparedManager(t, false, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))
		_, code, _ := m.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 99, Preview: boolPtr(false)}, nil)
		if code != http.StatusAccepted {
			t.Fatalf("code = %d, want 202", code)
		}
		<-started
		m.Shutdown()
		st, err := m.Status()
		if err != nil || st.Stage != "failed" || st.Error != "Update preparation stopped" {
			t.Fatalf("after Shutdown status = %+v, %v", st, err)
		}
	})
}

func TestCleanupStaleRemovesOrphanedPackagesUnlessLocked(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{lockDir: dir, state: Status{Stage: "idle"}}

	staleDir := filepath.Join(dir, "pkg-12345")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "package.ipk"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	// While lock is held, CleanupStale must not delete anything.
	lockPath := filepath.Join(dir, "lock")
	lockFile, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		t.Fatal(err)
	}
	m.CleanupStale()
	if _, err := os.Stat(staleDir); err != nil {
		lockFile.Close()
		t.Fatalf("CleanupStale removed package dir while lock was held: %v", err)
	}

	// Once lock is released, CleanupStale removes pkg-* and keeps lock file intact.
	lockFile.Close()
	m.CleanupStale()
	if _, err := os.Stat(staleDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale package dir still exists after CleanupStale: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file was removed by CleanupStale: %v", err)
	}
}
