package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"magitrickle/app"
	"magitrickle/updater"
)

type updateTestApp struct {
	app.Main
	upd *updater.Manager
}

func (a updateTestApp) Updater() *updater.Manager { return a.upd }
func (a updateTestApp) SaveConfig() error         { return nil }

func TestUpdateHandlers(t *testing.T) {
	router := NewRouter(updateTestApp{upd: updater.New()})

	// GET /system/update
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system/update", nil))
	var info updater.Info
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &info) != nil {
		t.Fatalf("GET /system/update = %d %q", w.Code, w.Body.String())
	}

	// GET /system/update/status
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system/update/status", nil))
	var status updater.Status
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &status) != nil {
		t.Fatalf("GET /system/update/status = %d %q", w.Code, w.Body.String())
	}

	// POST /system/update/install: cross-site and non-JSON rejected with 400.
	for _, tc := range []struct {
		ct, site, body string
	}{
		{"text/plain", "", `{"tag":"0.9.4","releaseId":1,"preview":false}`},
		{"application/json", "cross-site", `{"tag":"0.9.4","releaseId":1,"preview":false}`},
		{"application/json", "same-origin", `{bad`},
		{"application/json", "same-origin", `{"tag":"0.9.4","unknown":1}`},
		{"application/json", "same-origin", `{"tag":"` + strings.Repeat("a", 1200) + `"}`},
	} {
		w = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/system/update/install", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("POST install (%q,%q,%q) = %d, want 400", tc.ct, tc.site, tc.body, w.Code)
		}
	}

	// Valid JSON reaches updater.StartInstall (returns 403 when capability check fails in unit test).
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/system/update/install", strings.NewReader(`{"tag":"0.9.4","release_id":1,"preview":false}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("POST install valid JSON = %d %q, want 403", w.Code, w.Body.String())
	}
}
