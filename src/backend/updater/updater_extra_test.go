//go:build unix

package updater

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("stream reset") }
func (failingBody) Close() error             { return nil }

func TestUpdaterAdditionalErrorPaths(t *testing.T) {
	withBuildVars(t, "0.9.3", "aarch64", "1")
	pkgBytes := []byte("payload-bytes")

	// 1. installationBusy error when lock path is a directory -> Status() returns error.
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	mDir := &Manager{lockDir: dir, state: Status{Stage: "idle"}}
	if _, err := mDir.Status(); err == nil {
		t.Fatal("Status succeeded when lock path is a directory")
	}

	// 2. StartInstall fails with 500 when lockDir cannot be created (parent is a file).
	blocker := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(blocker, []byte("x"), 0o600)
	mBadLock, _, _ := makePreparedManager(t, false, nil)
	mBadLock.lockDir = filepath.Join(blocker, "lockdir")
	if _, code, _ := mBadLock.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, nil); code != http.StatusInternalServerError {
		t.Fatalf("MkdirAll fail code = %d, want 500", code)
	}

	// 3. Oversized GitHub JSON (> JSONLimit) fails preparation.
	mBig, _, _ := makePreparedManager(t, false, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return httpResp(http.StatusOK, bytes.Repeat([]byte(" "), JSONLimit+16), nil), nil
	}))
	if _, code, _ := mBig.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mBig.wg.Wait()
	if st, _ := mBig.Status(); st.Stage != "failed" || st.Error != "Cannot contact GitHub; try again later" {
		t.Fatalf("oversized JSON status = %+v", st)
	}

	// 4. Download body io.Copy error fails cleanly and removes temp files.
	mCopyErr, suffix, _ := makePreparedManager(t, false, nil)
	asset := "magitrickle_0.9.4-1_" + suffix
	meta := makeTestReleasePayload(t, "0.9.4", 11, asset, pkgBytes, "")
	mCopyErr.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return httpResp(http.StatusOK, meta, nil), nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: failingBody{}}, nil
	})
	if _, code, _ := mCopyErr.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 11, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mCopyErr.wg.Wait()
	if st, _ := mCopyErr.Status(); st.Stage != "failed" || st.Error != "Package download failed" {
		t.Fatalf("copy err status = %+v", st)
	}

	// 5. Download non-200 status fails cleanly.
	mDL404, suffix, _ := makePreparedManager(t, false, nil)
	asset = "magitrickle_0.9.4-1_" + suffix
	meta = makeTestReleasePayload(t, "0.9.4", 12, asset, pkgBytes, "")
	mDL404.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return httpResp(http.StatusOK, meta, nil), nil
		}
		return httpResp(http.StatusNotFound, nil, nil), nil
	})
	if _, code, _ := mDL404.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 12, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mDL404.wg.Wait()
	if st, _ := mDL404.Status(); st.Stage != "failed" || st.Error != "Package download failed" {
		t.Fatalf("dl 404 status = %+v", st)
	}

	// 6. cmd.Start fails when shell cannot be executed (non-ELF/empty file with +x bit).
	mExecErr, suffix, _ := makePreparedManager(t, false, nil)
	badShell := filepath.Join(t.TempDir(), "not-a-shell")
	_ = os.WriteFile(badShell, []byte("#!/nonexistent/interpreter\n"), 0o755)
	mExecErr.shellPath = badShell
	asset = "magitrickle_0.9.4-1_" + suffix
	meta = makeTestReleasePayload(t, "0.9.4", 13, asset, pkgBytes, "")
	mExecErr.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return httpResp(http.StatusOK, meta, nil), nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(pkgBytes))}, nil
	})
	if _, code, _ := mExecErr.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 13, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mExecErr.wg.Wait()
	if st, _ := mExecErr.Status(); st.Stage != "failed" || st.Error != "Cannot start package manager" {
		t.Fatalf("bad shell status = %+v", st)
	}

	// 7. StartInstall when lock file path is a directory -> OpenFile error (500).
	mOpenErr, _, _ := makePreparedManager(t, false, nil)
	if err := os.MkdirAll(filepath.Join(mOpenErr.lockDir, "lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := mOpenErr.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 1, Preview: boolPtr(false)}, nil); code != http.StatusInternalServerError {
		t.Fatalf("OpenFile dir code = %d, want 500", code)
	}

	// 8. StartInstall cancels previous cancel func & runPrepare handles MkdirTemp failure via bad TMPDIR.
	var prevCancelled bool
	mTmpErr, suffix, _ := makePreparedManager(t, false, nil)
	mTmpErr.cancel = func() { prevCancelled = true }
	asset = "magitrickle_0.9.4-1_" + suffix
	meta = makeTestReleasePayload(t, "0.9.4", 14, asset, pkgBytes, "")
	mTmpErr.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return httpResp(http.StatusOK, meta, nil), nil
	})
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-tmp"))
	if _, code, _ := mTmpErr.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 14, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mTmpErr.wg.Wait()
	if !prevCancelled {
		t.Error("previous cancel func was not invoked")
	}
	if st, _ := mTmpErr.Status(); st.Stage != "failed" || st.Error != "Cannot prepare package download" {
		t.Fatalf("MkdirTemp err status = %+v", st)
	}

	// 9. Context cancelled after download finishes hits post-verify ctx.Err() check.
	t.Setenv("TMPDIR", t.TempDir())
	mCancelVerify, suffix, _ := makePreparedManager(t, false, nil)
	asset = "magitrickle_0.9.4-1_" + suffix
	meta = makeTestReleasePayload(t, "0.9.4", 15, asset, pkgBytes, "")
	mCancelVerify.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			return httpResp(http.StatusOK, meta, nil), nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body: &cancelOnEOFBody{
				r: bytes.NewReader(pkgBytes),
				onEOF: func() {
					mCancelVerify.mu.Lock()
					cancel := mCancelVerify.cancel
					mCancelVerify.mu.Unlock()
					if cancel != nil {
						cancel()
					}
				},
			},
		}, nil
	})
	if _, code, _ := mCancelVerify.StartInstall(InstallRequest{Tag: "0.9.4", ReleaseID: 15, Preview: boolPtr(false)}, nil); code != http.StatusAccepted {
		t.Fatalf("code = %d", code)
	}
	mCancelVerify.wg.Wait()
	if st, _ := mCancelVerify.Status(); st.Stage != "failed" || st.Error != "Update preparation stopped" {
		t.Fatalf("cancel at verify status = %+v", st)
	}
}

type cancelOnEOFBody struct {
	r     *bytes.Reader
	onEOF func()
	fired bool
}

func (b *cancelOnEOFBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF && !b.fired {
		b.fired = true
		b.onEOF()
	}
	return n, err
}

func (b *cancelOnEOFBody) Close() error { return nil }
