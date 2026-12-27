package e2e

import (
	"net/http"
	"strings"
	"testing"
)

func TestUpdateEndpoints(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})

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
