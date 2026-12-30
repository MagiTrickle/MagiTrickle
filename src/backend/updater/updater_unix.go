//go:build unix

package updater

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"magitrickle/constant"
)

const installCommand = `
trap 'rm -f -- "$2"; rmdir -- "$4"' EXIT INT TERM HUP
exec </dev/null
umask 077
{
  if [ "$5" = apk ]; then
    "$1" add --allow-untrusted "$2"
  else
    "$1" install "$2"
  fi
  if ! pidof "magitrickled" >/dev/null 2>&1; then
    "$3" start
  fi
} 3>&-
`

type Manager struct {
	lockDir string
	pkgDir  string // defaults to lockDir

	// Optional overrides for unit tests; zero values use production defaults.
	transport http.RoundTripper
	geteuid   func() int
	shellPath string
	initPath  string
	detect    func(string) (string, string, bool, bool)

	mu     sync.Mutex
	state  Status
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func New() *Manager {
	return &Manager{
		lockDir: filepath.Join(os.TempDir(), "magitrickle", "update"),
		state:   Status{Stage: "idle"},
	}
}

func (m *Manager) pkgParentDir() string {
	if m.pkgDir != "" {
		return m.pkgDir
	}
	return m.lockDir
}

// CleanupStale удаляет осиротевшие временные папки со скачанными пакетами
// от прерванных обновлений, если сейчас не идёт активная установка.
func (m *Manager) CleanupStale() {
	if busy, err := m.installationBusy(); err != nil || busy {
		return
	}
	removeMatchingSubdirs(m.pkgParentDir(), "pkg-")
}

func removeMatchingSubdirs(dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), prefix) {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

func (m *Manager) capability() (suffix, manager string, isAPK bool, reason string) {
	detect := detectPlatform
	if m.detect != nil {
		detect = m.detect
	}
	suffix, manager, isAPK, ok := detect(constant.BuildTarget)
	if !ok {
		return "", "", false, "Unsupported build target"
	}
	if _, ok := ParseVersion(constant.Version, installedRevision()); !ok {
		return suffix, manager, isAPK, "Unknown installed version"
	}
	euid := os.Geteuid
	if m.geteuid != nil {
		euid = m.geteuid
	}
	shell := installShell
	if m.shellPath != "" {
		shell = m.shellPath
	}
	if euid() != 0 || !isExecutable(shell) || !isExecutable(manager) {
		return suffix, manager, isAPK, "Installer unavailable"
	}
	return suffix, manager, isAPK, ""
}

func (m *Manager) Info() Info {
	suffix, _, _, reason := m.capability()
	return Info{
		InstalledVersion:  constant.Version,
		InstalledRevision: installedRevision(),
		AssetSuffix:       suffix,
		CanInstall:        reason == "",
		Reason:            reason,
	}
}

func (m *Manager) installationBusy() (bool, error) {
	f, err := os.OpenFile(filepath.Join(m.lockDir, "lock"), os.O_RDWR, 0600)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

func (m *Manager) Status() (Status, error) {
	m.mu.Lock()
	snap := m.state
	m.mu.Unlock()

	busy, err := m.installationBusy()
	if err != nil {
		return Status{}, errors.New("Cannot read update status")
	}
	if busy {
		if snap.JobID == "" {
			return Status{Stage: "installing", External: true}, nil
		}
		return snap, nil
	}
	if snap.JobID == "" || snap.Stage == "installing" {
		return Status{Stage: "idle"}, nil
	}
	return snap, nil
}

func (m *Manager) StartInstall(req InstallRequest, saveConfig func() error) (Status, int, string) {
	suffix, managerPath, isAPK, reason := m.capability()
	if reason != "" {
		return Status{}, http.StatusForbidden, reason
	}
	if req.Preview == nil || req.ReleaseID <= 0 {
		return Status{}, http.StatusBadRequest, "Invalid or non-newer release"
	}
	current, okCurrent := ParseVersion(constant.Version, installedRevision())
	if !okCurrent {
		return Status{}, http.StatusBadRequest, "Invalid or non-newer release"
	}
	target, _, errKey := validateTargetTag(req.Tag, *req.Preview, current)
	if errKey != "" {
		return Status{}, http.StatusBadRequest, "Invalid or non-newer release"
	}

	if err := os.MkdirAll(m.lockDir, 0700); err != nil {
		return Status{}, http.StatusInternalServerError, "Cannot prepare update"
	}
	lockFile, err := os.OpenFile(filepath.Join(m.lockDir, "lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return Status{}, http.StatusInternalServerError, "Cannot prepare update"
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			return Status{}, http.StatusConflict, "An update is already running"
		}
		return Status{}, http.StatusInternalServerError, "Cannot prepare update"
	}
	removeMatchingSubdirs(m.pkgParentDir(), "pkg-")

	if saveConfig != nil {
		if err := saveConfig(); err != nil {
			lockFile.Close()
			return Status{}, http.StatusInternalServerError, "Cannot save configuration before update"
		}
	}

	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		lockFile.Close()
		return Status{}, http.StatusInternalServerError, "Cannot prepare update"
	}
	jobID := hex.EncodeToString(idBytes[:])

	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	prevCancel := m.cancel
	m.cancel = cancel
	m.state = Status{
		Stage:          "queued",
		JobID:          jobID,
		Tag:            req.Tag,
		TargetVersion:  target.Base,
		TargetRevision: target.Revision,
	}
	accepted := m.state
	m.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer lockFile.Close()
		m.runPrepare(ctx, req, suffix, managerPath, isAPK, lockFile)
	}()

	return accepted, http.StatusAccepted, ""
}

func (m *Manager) setStage(stage, errMsg string) {
	m.mu.Lock()
	m.state.Stage = stage
	m.state.Error = errMsg
	m.mu.Unlock()
}

func (m *Manager) runPrepare(ctx context.Context, req InstallRequest,
	suffix, managerPath string, isAPK bool, lockFile *os.File) {
	fail := func(msg string) {
		if ctx.Err() != nil {
			msg = "Update preparation stopped"
		}
		m.setStage("failed", msg)
	}

	client := &http.Client{
		Timeout:   180 * time.Second,
		Transport: m.transport,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 4 || !DownloadHostAllowed(r.URL.String()) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	m.setStage("checking", "")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseAPI+"?per_page=100", nil)
	if err != nil {
		fail("Cannot contact GitHub; try again later")
		return
	}
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("User-Agent", "magitrickled-update/1")

	resp, err := client.Do(httpReq)
	if err != nil {
		fail("Cannot contact GitHub; try again later")
		return
	}
	metaBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, JSONLimit+1))
	resp.Body.Close()
	if readErr != nil || resp.StatusCode != http.StatusOK || len(metaBytes) > JSONLimit {
		fail("Cannot contact GitHub; try again later")
		return
	}

	asset, errKey := Resolve(metaBytes, *req.Preview, req.Tag, req.ReleaseID, suffix,
		constant.Version, installedRevision())
	if errKey != "" {
		fail(errKey)
		return
	}
	m.mu.Lock()
	m.state.TargetVersion = asset.Version
	m.state.TargetRevision = asset.Revision
	m.mu.Unlock()

	tmpDir, err := os.MkdirTemp(m.pkgParentDir(), "pkg-*")
	if err != nil {
		fail("Cannot prepare package download")
		return
	}
	ext := "ipk"
	if isAPK {
		ext = "apk"
	}
	pkgPath := filepath.Join(tmpDir, "package."+ext)
	handedOff := false
	defer func() {
		if !handedOff {
			_ = os.Remove(pkgPath)
			_ = os.Remove(tmpDir)
		}
	}()

	pkgFile, err := os.OpenFile(pkgPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		fail("Cannot prepare package download")
		return
	}

	m.setStage("downloading", "")
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil || !DownloadHostAllowed(asset.URL) {
		pkgFile.Close()
		fail("Package download failed")
		return
	}
	dlReq.Header.Set("User-Agent", "magitrickled-update/1")
	dlResp, err := client.Do(dlReq)
	if err != nil || dlResp.StatusCode != http.StatusOK {
		if dlResp != nil {
			dlResp.Body.Close()
		}
		pkgFile.Close()
		fail("Package download failed")
		return
	}

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(pkgFile, hasher), io.LimitReader(dlResp.Body, asset.Size+1))
	dlResp.Body.Close()
	syncErr := pkgFile.Sync()
	closeErr := pkgFile.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		fail("Package download failed")
		return
	}

	m.setStage("verifying", "")
	if written != asset.Size || hex.EncodeToString(hasher.Sum(nil)) != asset.SHA256 {
		fail("Package checksum mismatch")
		return
	}
	if ctx.Err() != nil {
		fail("Update preparation stopped")
		return
	}

	m.setStage("installing", "")
	shell := installShell
	if m.shellPath != "" {
		shell = m.shellPath
	}
	initBin := initScript
	if m.initPath != "" {
		initBin = m.initPath
	}
	cmd := exec.Command(shell, "-c", installCommand, "magitrickle-install",
		managerPath, pkgPath, initBin, tmpDir, ext)
	cmd.Env = []string{
		"PATH=/opt/sbin:/opt/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LC_ALL=C",
		"HOME=/root",
	}
	cmd.ExtraFiles = []*os.File{lockFile}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if console, err := os.OpenFile("/dev/console", os.O_WRONLY, 0); err == nil {
		cmd.Stdout = console
		cmd.Stderr = console
		defer console.Close()
	}
	if err := cmd.Start(); err != nil {
		fail("Cannot start package manager")
		return
	}
	handedOff = true
	_ = cmd.Process.Release()
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}
