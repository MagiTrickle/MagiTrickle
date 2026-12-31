package magitrickle

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"magitrickle/constant"
	"magitrickle/models"
)

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomicStream(path, perm, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func TestWriteFileAtomicReplacesContentAndLeavesNoTempFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := writeFileAtomic(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content = %q", got)
	}
	assertNoTempFiles(t, path)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

// If the new file cannot be put in place, the old one stays untouched and the temporary file is removed.
func TestWriteFileAtomicKeepsTargetWhenRenameFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// A non-empty directory under the target name makes the rename fail.
	if err := os.MkdirAll(filepath.Join(path, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := writeFileAtomic(path, []byte("new"), 0o600); err == nil {
		t.Fatal("want an error")
	}

	if _, err := os.Stat(filepath.Join(path, "keep")); err != nil {
		t.Errorf("target was damaged: %v", err)
	}
	assertNoTempFiles(t, path)
}

func assertNoTempFiles(t *testing.T, path string) {
	t.Helper()
	left, _ := filepath.Glob(path + ".*.tmp")
	if len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// Saves from the API and from the subscription updater can overlap; none may fail or leave a mix behind.
func TestWriteFileAtomicConcurrentCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := make(map[string]bool)
	for i := 0; i < 32; i++ {
		contents[strings.Repeat(string(rune('a'+i%26)), 1000+i)] = true
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(contents))
	for c := range contents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- writeFileAtomic(path, []byte(c), 0o600)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("writeFileAtomic: %v", err)
		}
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !contents[string(got)] {
		t.Errorf("the file holds none of the written contents (%d bytes)", len(got))
	}
	assertNoTempFiles(t, path)
}

// A reload that fails halfway must not leave part of the file applied.
func TestFailedLoadDoesNotChangeTheRunningConfig(t *testing.T) {
	tests := map[string]string{
		"type error after valid keys": "configVersion: 0.1.0\napp:\n  httpWeb:\n    host:\n      port: 9999\n  dnsProxy:\n    maxConcurrent: not-a-number\n",
		"unsupported version":         "configVersion: 9.9.9\napp:\n  httpWeb:\n    host:\n      port: 9999\n",
		"broken yaml":                 "app: [this is: not valid\n  yaml",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			a := &App{}
			defaults := constant.DefaultAppConfig
			a.config.Store(&defaults)

			if err := a.loadConfigFile(path); err == nil {
				t.Fatal("want an error")
			}

			if a.cfg().HTTPWeb.Host.Port != constant.DefaultAppConfig.HTTPWeb.Host.Port {
				t.Errorf("port = %d, the failed load changed the running config", a.cfg().HTTPWeb.Host.Port)
			}
		})
	}
}

func TestWriteFileAtomicStreamRemovesTempOnWriteError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomicStream(path, 0o600, func(w io.Writer) error {
		_, _ = w.Write([]byte("partial"))
		return errors.New("disk full")
	})
	if err == nil {
		t.Fatal("want error")
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("target content = %q, want old", got)
	}
	assertNoTempFiles(t, path)
}

func TestLoadConfigFileRepairsOutOfRangePriorities(t *testing.T) {
	content := `configVersion: 0.9.0
app: {}
groups:
  - id: "00000001"
    name: missing
    interface: wg0
  - id: "00000002"
    name: zero
    interface: wg0
    priority: 0
  - id: "00000003"
    name: negative
    interface: wg0
    priority: -1
  - id: "00000004"
    name: too-high
    interface: wg0
    priority: 1000
  - id: "00000005"
    name: overflow-u16
    interface: wg0
    priority: 70000
  - id: "00000006"
    name: valid
    interface: wg0
    priority: 1
subscriptions:
  - id: "00000011"
    name: missing
    interface: wg0
    url: https://example.com/1
  - id: "00000012"
    name: negative
    interface: wg0
    priority: -5
    url: https://example.com/2
  - id: "00000013"
    name: overflow-u16
    interface: wg0
    priority: 70000
    url: https://example.com/3
  - id: "00000014"
    name: valid
    interface: wg0
    priority: 999
    url: https://example.com/4
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &App{}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.loadConfigFile(path); err != nil {
		t.Fatalf("loadConfigFile failed on out-of-range priorities: %v", err)
	}

	wantGroups := []int{
		models.DefaultGroupPriority,
		models.DefaultGroupPriority,
		models.DefaultGroupPriority,
		models.DefaultGroupPriority,
		models.DefaultGroupPriority,
		1,
	}
	for i, want := range wantGroups {
		if got := a.Groups()[i].Priority; got != want {
			t.Errorf("group[%d] priority = %d, want %d", i, got, want)
		}
	}
	wantSubs := []int{
		models.DefaultSubscriptionPriority,
		models.DefaultSubscriptionPriority,
		models.DefaultSubscriptionPriority,
		999,
	}
	for i, want := range wantSubs {
		if got := a.Subscriptions()[i].Priority; got != want {
			t.Errorf("subscription[%d] priority = %d, want %d", i, got, want)
		}
	}
}
