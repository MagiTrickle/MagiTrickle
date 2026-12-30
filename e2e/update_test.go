package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestUpdateEndpoints(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})

	var info struct {
		InstalledVersion  string `json:"installed_version"`
		InstalledRevision uint32 `json:"installed_revision"`
		AssetSuffix       string `json:"asset_suffix"`
		CanInstall        bool   `json:"can_install"`
		Reason            string `json:"reason"`
	}
	api.OK(t, "GET", "/system/update", nil, &info)
	if info.InstalledVersion == "" || info.InstalledRevision == 0 {
		t.Fatalf("unexpected /system/update info: %+v", info)
	}
	if !info.CanInstall {
		t.Errorf("expected packaged daemon to support updates, got reason=%q (%+v)", info.Reason, info)
	}
	wantPrefix := "openwrt_"
	if isEntware {
		wantPrefix = "entware_"
	}
	if !strings.HasPrefix(info.AssetSuffix, wantPrefix) {
		t.Errorf("unexpected asset_suffix: %q (want prefix %q)", info.AssetSuffix, wantPrefix)
	}

	var status struct {
		Stage string `json:"stage"`
	}
	api.OK(t, "GET", "/system/update/status", nil, &status)
	if status.Stage != "idle" {
		t.Errorf("initial update stage = %q, want idle", status.Stage)
	}

	// Cross-site and non-JSON POST requests must be rejected before contacting GitHub.
	req, err := http.NewRequest(http.MethodPost, mtBase+"/system/update/install", strings.NewReader(`{"tag":"99.0.0","release_id":1,"preview":false}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("cross-site install = %d, want 400", resp.StatusCode)
	}

	req2, err := http.NewRequest(http.MethodPost, mtBase+"/system/update/install", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set("Content-Type", "text/plain")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Errorf("non-JSON install = %d, want 400", resp2.StatusCode)
	}

	// Downgrades and invalid tags are rejected synchronously without hitting GitHub.
	if code := api.Status(t, http.MethodPost, "/system/update/install", map[string]any{
		"tag":        "0.0.1",
		"release_id": 1,
		"preview":    false,
	}); code != http.StatusBadRequest {
		t.Errorf("downgrade install = %d, want 400", code)
	}
	if code := api.Status(t, http.MethodPost, "/system/update/install", map[string]any{
		"tag":        "Pre-release",
		"release_id": 1,
		"preview":    false,
	}); code != http.StatusBadRequest {
		t.Errorf("non-version tag on stable channel = %d, want 400", code)
	}
}

// An external process holding the updater lock must be reported as installing (external=true)
// and cause POST /system/update/install to fail synchronously with 409 Conflict.
func TestUpdateExternalLockConflictAndStatus(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})

	const lockPath = "/tmp/magitrickle/update/lock"
	p, err := rt.Spawn("helper-flock", "/opt/tmp/helper flock "+lockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !p.Exited() {
			_ = p.Stop(5 * time.Second)
		}
		rt.Run("rm -f " + lockPath)
	})
	WaitFor(t, 10*time.Second, "helper flock acquired", func() bool {
		if p.Exited() {
			t.Fatalf("helper flock exited early: %s", p.Log.String())
		}
		return strings.Contains(p.Log.String(), "LOCKED")
	})

	type updateStatus struct {
		Stage    string `json:"stage"`
		External bool   `json:"external"`
	}
	var status updateStatus
	api.OK(t, "GET", "/system/update/status", nil, &status)
	if status.Stage != "installing" || !status.External {
		t.Fatalf("locked /system/update/status = %+v, want installing/external=true", status)
	}

	if code := api.Status(t, http.MethodPost, "/system/update/install", map[string]any{
		"tag":        "99.0.0",
		"release_id": 1,
		"preview":    false,
	}); code != http.StatusConflict {
		t.Errorf("install while lock held = %d, want 409", code)
	}

	if err := p.Stop(5 * time.Second); err != nil {
		t.Fatalf("stop helper flock: %v", err)
	}
	WaitFor(t, 10*time.Second, "update status back to idle", func() bool {
		var next updateStatus
		api.OK(t, "GET", "/system/update/status", nil, &next)
		return next.Stage == "idle" && !next.External
	})
}
