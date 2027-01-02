package magitrickle

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/intID"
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
			dir := t.TempDir()
			path := filepath.Join(dir, appConfigFileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			a := &App{stateDir: dir}
			defaults := constant.DefaultAppConfig
			a.config.Store(&defaults)

			if err := a.migrateLegacyConfigIfNeeded(dir); err == nil {
				t.Fatal("migrateLegacyConfigIfNeeded: want an error")
			}
			if _, err := os.Stat(filepath.Join(dir, legacyBackupFileName)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("failed migration created backup file: %v", err)
			}
			if err := a.LoadConfig(); err == nil {
				t.Fatal("LoadConfig: want an error")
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
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, rulesFileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.LoadConfig(); err != nil {
		t.Fatalf("LoadConfig failed on out-of-range priorities: %v", err)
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

func statOf(t *testing.T, path string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	return st
}

func TestSplitSaveSkipsUnchangedFiles(t *testing.T) {
	oldVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() { constant.Version = oldVer })

	dir := t.TempDir()
	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.LoadConfig(); err != nil {
		t.Fatalf("initial LoadConfig: %v", err)
	}

	sub1ID := intID.ID{0xaa, 0x00, 0x00, 0x01}
	sub2ID := intID.ID{0xaa, 0x00, 0x00, 0x02}
	if err := a.AddGroup(&models.Group{
		ID: intID.ID{0x11, 0x22, 0x33, 0x44}, Name: "UserGroup", Color: "#ffffff",
		Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{{ID: intID.ID{1}, Type: models.RuleTypeDomain, Rule: "a.example", Enable: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.ReplaceSubscriptions([]*models.Subscription{
		{
			ID: sub1ID, Name: "Sub1", Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority,
			URL: "https://example.com/1.txt", Interval: 3600, LastUpdate: 1700000001,
			Rules: []*models.SubscriptionRule{{ID: intID.ID{2}, Type: models.RuleTypeNamespace, Rule: "sub1.example", Enable: true}},
		},
		{
			ID: sub2ID, Name: "Sub2", Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority,
			URL: "https://example.com/2.txt", Interval: 3600, LastUpdate: 1700000002,
			Rules: []*models.SubscriptionRule{{ID: intID.ID{3}, Type: models.RuleTypeNamespace, Rule: "sub2.example", Enable: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	appPath := filepath.Join(dir, appConfigFileName)
	rulesPath := filepath.Join(dir, rulesFileName)
	sub1Path := filepath.Join(a.subCacheDirPath(), sub1ID.String()+subCacheExt)
	sub2Path := filepath.Join(a.subCacheDirPath(), sub2ID.String()+subCacheExt)

	// 1. No-op save touches zero files.
	appSt := statOf(t, appPath)
	rulesSt := statOf(t, rulesPath)
	sub1St := statOf(t, sub1Path)
	sub2St := statOf(t, sub2Path)
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("no-op SaveConfig: %v", err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) || !os.SameFile(statOf(t, rulesPath), rulesSt) ||
		!os.SameFile(statOf(t, sub1Path), sub1St) || !os.SameFile(statOf(t, sub2Path), sub2St) {
		t.Fatal("no-op SaveConfig rewrote unchanged files")
	}

	// 2. Editing a group rewrites ONLY rules.yaml.
	if _, err := a.UpdateGroup(intID.ID{0x11, 0x22, 0x33, 0x44}, func(cur *models.Group) (*models.Group, error) {
		g := cur.Clone()
		g.Name = "RenamedGroup"
		return g, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("group SaveConfig: %v", err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) {
		t.Error("config.yaml was rewritten after group edit")
	}
	if os.SameFile(statOf(t, rulesPath), rulesSt) {
		t.Error("rules.yaml was not updated after group edit")
	}
	if !os.SameFile(statOf(t, sub1Path), sub1St) || !os.SameFile(statOf(t, sub2Path), sub2St) {
		t.Error("subscription cache files were rewritten after group edit")
	}

	// 3. Updating one subscription's cached rules rewrites ONLY that subscription's cache file.
	rulesSt = statOf(t, rulesPath)
	subs := a.Subscriptions()
	updatedSub1 := subs[0].Clone()
	updatedSub1.LastUpdate = 1700000100
	updatedSub1.Rules = []*models.SubscriptionRule{{ID: intID.ID{2}, Type: models.RuleTypeNamespace, Rule: "changed.example", Enable: true}}
	if err := a.ReplaceSubscriptions([]*models.Subscription{updatedSub1, subs[1]}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("sub cache SaveConfig: %v", err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) {
		t.Error("config.yaml was rewritten after subscription cache update")
	}
	if !os.SameFile(statOf(t, rulesPath), rulesSt) {
		t.Error("rules.yaml was rewritten after subscription cache update")
	}
	if os.SameFile(statOf(t, sub1Path), sub1St) {
		t.Error("updated subscription cache was not written")
	}
	if !os.SameFile(statOf(t, sub2Path), sub2St) {
		t.Error("unchanged subscription cache was rewritten")
	}

	// 4. Changing an app flag rewrites ONLY config.yaml.
	sub1St = statOf(t, sub1Path)
	nextCfg := a.Config()
	nextCfg.LogLevel = "debug"
	a.config.Store(&nextCfg)
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("app SaveConfig: %v", err)
	}
	if os.SameFile(statOf(t, appPath), appSt) {
		t.Error("config.yaml was not updated after app flag change")
	}
	if !os.SameFile(statOf(t, rulesPath), rulesSt) || !os.SameFile(statOf(t, sub1Path), sub1St) || !os.SameFile(statOf(t, sub2Path), sub2St) {
		t.Error("rules or cache files were rewritten after app flag change")
	}

	// 5. Deleting a subscription removes its orphaned cache file.
	if removed, err := a.RemoveSubscriptionByID(sub2ID); !removed || err != nil {
		t.Fatalf("RemoveSubscriptionByID: (%v, %v)", removed, err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("delete sub SaveConfig: %v", err)
	}
	if _, err := os.Stat(sub2Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphaned cache file %s was not removed: %v", sub2Path, err)
	}

	// 6. Fresh App loads all state identically and a no-op SaveConfig still writes nothing.
	reloaded := &App{stateDir: dir}
	defaults2 := constant.DefaultAppConfig
	reloaded.config.Store(&defaults2)
	if err := reloaded.LoadConfig(); err != nil {
		t.Fatalf("reloaded LoadConfig: %v", err)
	}
	if reloaded.Config().LogLevel != "debug" || len(reloaded.Groups()) != 1 || reloaded.Groups()[0].Name != "RenamedGroup" {
		t.Fatalf("reloaded state mismatch: log=%s groups=%+v", reloaded.Config().LogLevel, reloaded.Groups())
	}
	if gotSubs := reloaded.Subscriptions(); len(gotSubs) != 1 || len(gotSubs[0].Rules) != 1 || gotSubs[0].Rules[0].Rule != "changed.example" {
		t.Fatalf("reloaded subscriptions mismatch: %+v", gotSubs)
	}
	appSt = statOf(t, appPath)
	rulesSt = statOf(t, rulesPath)
	sub1St = statOf(t, sub1Path)
	if err := reloaded.SaveConfig(); err != nil {
		t.Fatalf("reloaded no-op SaveConfig: %v", err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) || !os.SameFile(statOf(t, rulesPath), rulesSt) || !os.SameFile(statOf(t, sub1Path), sub1St) {
		t.Fatal("reloaded no-op SaveConfig rewrote unchanged files on boot")
	}

	// 7. External corruption followed by failed reload must still let SaveConfig restore rules.yaml.
	if err := os.WriteFile(rulesPath, []byte("groups: [broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.LoadConfig(); err == nil {
		t.Fatal("LoadConfig succeeded on corrupted rules.yaml")
	}
	if err := reloaded.SaveConfig(); err != nil {
		t.Fatalf("SaveConfig after failed reload: %v", err)
	}
	if restored, _ := os.ReadFile(rulesPath); !strings.Contains(string(restored), "RenamedGroup") {
		t.Fatalf("SaveConfig did not restore rules.yaml after external corruption:\n%s", restored)
	}
}

func TestLegacyMonolithicMigrationBeatsDefaultRulesFile(t *testing.T) {
	oldVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() { constant.Version = oldVer })

	dir := t.TempDir()
	// Simulate package upgrade: old user monolithic config.yaml + newly extracted default rules.yaml.
	legacyConfig := `configVersion: 0.7.0
app:
  logLevel: warn
groups:
  - id: "11223344"
    name: UserLegacyGroup
    color: "#112233"
    interface: wg0
    enable: true
    priority: 250
    rules:
      - id: "00000001"
        type: domain
        rule: legacy.example
        enable: true
subscriptions:
  - id: "aabbccdd"
    name: UserSub
    interface: wg0
    enable: true
    priority: 100
    url: https://example.com/list.txt
    interval: 3600
    last_update: 1700000555
    rules:
      - id: "00000010"
        rule: keep.example
        type: namespace
        enable: true
      - id: "00000011"
        rule: muted.example
        type: domain
        enable: false
`
	defaultRules := `configVersion: 0.7.0
groups:
  - id: "d663876a"
    name: Example
    interface: nwg0
    enable: false
subscriptions: []
`
	if err := os.WriteFile(filepath.Join(dir, appConfigFileName), []byte(legacyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rulesFileName), []byte(defaultRules), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.migrateLegacyConfigIfNeeded(dir); err != nil {
		t.Fatalf("migrateLegacyConfigIfNeeded: %v", err)
	}
	if err := a.LoadConfig(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	// Backup of the original monolithic config.yaml must exist verbatim right after startup migration.
	backupPath := filepath.Join(dir, legacyBackupFileName)
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read config.yaml.bak: %v", err)
	}
	if string(backupBytes) != legacyConfig {
		t.Fatalf("config.yaml.bak differs from original monolithic config")
	}

	if len(a.Groups()) != 1 || a.Groups()[0].Name != "UserLegacyGroup" {
		t.Fatalf("legacy groups were shadowed by default rules.yaml: %+v", a.Groups())
	}
	if len(a.Subscriptions()) != 1 || len(a.Subscriptions()[0].Rules) != 2 {
		t.Fatalf("legacy subscription not loaded: %+v", a.Subscriptions())
	}
	if len(a.Subscriptions()[0].Overrides) != 1 || a.Subscriptions()[0].Overrides[0].Rule != "muted.example" {
		t.Fatalf("legacy subscription overrides not extracted: %+v", a.Subscriptions()[0].Overrides)
	}

	appPath := filepath.Join(dir, appConfigFileName)
	rulesPath := filepath.Join(dir, rulesFileName)
	cachePath := filepath.Join(a.subCacheDirPath(), "aabbccdd"+subCacheExt)

	appBytes, _ := os.ReadFile(appPath)
	if strings.Contains(string(appBytes), "groups:") || strings.Contains(string(appBytes), "subscriptions:") {
		t.Fatalf("migrated config.yaml still contains groups/subscriptions:\n%s", appBytes)
	}
	rulesBytes, _ := os.ReadFile(rulesPath)
	if !strings.Contains(string(rulesBytes), "UserLegacyGroup") || !strings.Contains(string(rulesBytes), "muted.example") {
		t.Fatalf("migrated rules.yaml missing user data:\n%s", rulesBytes)
	}
	if strings.Contains(string(rulesBytes), "keep.example") || strings.Contains(string(rulesBytes), "last_update:") {
		t.Fatalf("migrated rules.yaml should not contain cached subscription rules:\n%s", rulesBytes)
	}

	// Next SaveConfig without edits should touch zero files, and a second startup migration must be a no-op.
	appSt := statOf(t, appPath)
	rulesSt := statOf(t, rulesPath)
	cacheSt := statOf(t, cachePath)
	bakSt := statOf(t, backupPath)
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("no-op SaveConfig after migration: %v", err)
	}
	if err := a.migrateLegacyConfigIfNeeded(dir); err != nil {
		t.Fatalf("second migrateLegacyConfigIfNeeded: %v", err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) || !os.SameFile(statOf(t, rulesPath), rulesSt) ||
		!os.SameFile(statOf(t, cachePath), cacheSt) || !os.SameFile(statOf(t, backupPath), bakSt) {
		t.Fatal("no-op save or repeated migration rewrote already migrated files")
	}

	b := &App{stateDir: dir}
	defaults2 := constant.DefaultAppConfig
	b.config.Store(&defaults2)
	if err := b.LoadConfig(); err != nil {
		t.Fatalf("post-migration LoadConfig: %v", err)
	}
	if b.Config().LogLevel != "warn" || len(b.Groups()) != 1 || b.Groups()[0].Name != "UserLegacyGroup" {
		t.Fatalf("post-migration state mismatch: %+v %+v", b.Config().LogLevel, b.Groups())
	}
	gotSub := b.Subscriptions()[0]
	if gotSub.LastUpdate != 1700000555 || len(gotSub.Rules) != 2 || gotSub.Rules[1].Enable || gotSub.Rules[1].Type != models.RuleTypeDomain {
		t.Fatalf("post-migration subscription mismatch: %+v %+v", gotSub, gotSub.Rules)
	}
}

func TestMissingOrCorruptedCacheRefetchesWithOverrides(t *testing.T) {
	oldVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() { constant.Version = oldVer })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("keep.example\nmuted.example\ntyped.example\n"))
	}))
	defer server.Close()

	dir := t.TempDir()
	subID := intID.ID{0x0a, 0x0b, 0x0c, 0x0d}
	disabled := false

	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if err := a.AddSubscription(&models.Subscription{
		ID: subID, Name: "Portable", Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority,
		URL: server.URL, Interval: 3600, LastUpdate: 1700000000,
		Overrides: []models.SubscriptionOverride{
			{Rule: "muted.example", Enable: &disabled},
			{Rule: "typed.example", Type: models.RuleTypeDomain},
		},
		Rules: []*models.SubscriptionRule{
			{ID: intID.ID{1}, Rule: "keep.example", Type: models.RuleTypeNamespace, Enable: true},
			{ID: intID.ID{2}, Rule: "muted.example", Type: models.RuleTypeNamespace, Enable: false},
			{ID: intID.ID{3}, Rule: "typed.example", Type: models.RuleTypeDomain, Enable: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatal(err)
	}

	// Corrupt the cache file — LoadConfig must still succeed and treat cache as missing.
	cachePath := filepath.Join(a.subCacheDirPath(), subID.String()+subCacheExt)
	if err := os.WriteFile(cachePath, []byte("not-a-valid-cache"), 0o600); err != nil {
		t.Fatal(err)
	}

	b := &App{stateDir: dir}
	defaults2 := constant.DefaultAppConfig
	b.config.Store(&defaults2)
	if err := b.LoadConfig(); err != nil {
		t.Fatalf("LoadConfig failed on corrupted tmp cache: %v", err)
	}
	if got := b.Subscriptions()[0]; len(got.Rules) != 0 || got.LastUpdate != 0 || len(got.Overrides) != 2 {
		t.Fatalf("unexpected state after corrupted cache: rules=%d lastUpdate=%d overrides=%+v", len(got.Rules), got.LastUpdate, got.Overrides)
	}

	// Record file identity to verify refetch writes ONLY tmp cache.
	appPath := filepath.Join(dir, appConfigFileName)
	rulesPath := filepath.Join(dir, rulesFileName)
	appSt := statOf(t, appPath)
	rulesSt := statOf(t, rulesPath)

	changed, err := b.syncDueSubscriptions(context.Background(), time.Unix(1800000000, 0))
	if err != nil || !changed {
		t.Fatalf("syncDueSubscriptions = (%v, %v), want (true, nil)", changed, err)
	}
	if !os.SameFile(statOf(t, appPath), appSt) || !os.SameFile(statOf(t, rulesPath), rulesSt) {
		t.Error("refetching missing cache rewrote config.yaml or rules.yaml")
	}

	byRule := map[string]*models.SubscriptionRule{}
	for _, r := range b.Subscriptions()[0].Rules {
		byRule[r.Rule] = r
	}
	if len(byRule) != 3 || !byRule["keep.example"].Enable || byRule["muted.example"].Enable || byRule["typed.example"].Type != models.RuleTypeDomain {
		t.Fatalf("overrides were not preserved across missing-cache refetch: %+v", byRule)
	}
}

func TestInvalidRulesFileFailsAtomically(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, appConfigFileName), []byte("configVersion: 0.7.0\napp:\n  logLevel: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rulesFileName), []byte("configVersion: 9.9.9\ngroups: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.LoadConfig(); !errors.Is(err, ErrConfigUnsupportedVersion) {
		t.Fatalf("LoadConfig with bad rules version = %v, want ErrConfigUnsupportedVersion", err)
	}
	if a.Config().LogLevel != constant.DefaultAppConfig.LogLevel {
		t.Errorf("failed rules load modified app config: LogLevel = %q", a.Config().LogLevel)
	}
}

func TestDefaultSubCacheDirIsInTempDir(t *testing.T) {
	want := filepath.Join(os.TempDir(), "magitrickle", "subscriptions")
	if got := (&App{}).subCacheDirPath(); got != want {
		t.Errorf("subCacheDirPath() = %q, want %q", got, want)
	}
}

func TestSubCachePersistsBodyHashAndSweepsStaleTmp(t *testing.T) {
	oldVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() { constant.Version = oldVer })

	dir := t.TempDir()
	a := &App{stateDir: dir}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	if err := a.LoadConfig(); err != nil {
		t.Fatal(err)
	}

	subID := intID.ID{0xca, 0xfe, 0xba, 0xbe}
	wantHash := [32]byte{1, 2, 3, 4, 5, 6, 7, 8}
	if err := a.ReplaceSubscriptions([]*models.Subscription{
		{
			ID: subID, Name: "Hashed", Interface: "wg0", Enable: true,
			Priority: models.DefaultSubscriptionPriority, URL: "https://example.com/list.txt",
			Interval: 3600, LastUpdate: 1700000123, BodyHash: wantHash,
			Rules: []*models.SubscriptionRule{{ID: intID.ID{1}, Rule: "a.example", Type: models.RuleTypeNamespace, Enable: true}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatal(err)
	}

	staleTmp := filepath.Join(a.subCacheDirPath(), subID.String()+".bin.12345.tmp")
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale temp file %s was not removed: %v", staleTmp, err)
	}

	b := &App{stateDir: dir}
	defaults2 := constant.DefaultAppConfig
	b.config.Store(&defaults2)
	if err := b.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	if got := b.Subscriptions()[0].BodyHash; got != wantHash {
		t.Fatalf("reloaded BodyHash = %x, want %x", got, wantHash)
	}
}
