package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeSkin(t *testing.T) {
	root := t.TempDir()
	skinsDir := filepath.Join(root, "skins")
	defaultDir := filepath.Join(skinsDir, "default")
	if err := os.MkdirAll(filepath.Join(defaultDir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(defaultDir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(defaultDir, "dirindex", "index.html"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "index.html"), []byte("<h1>hello</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "subdir", "index.html"), []byte("<p>sub</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "manifest.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "app.webmanifest"), []byte(`{"name":"MagiTrickle"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defaultDir, "font.woff2"), []byte("not-a-real-header"), 0o644); err != nil {
		t.Fatal(err)
	}

	req := func(method, target, skin string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		serveSkin(skinsDir, skin, w, r)
		return w
	}

	// Serves index.html with Last-Modified and handles If-Modified-Since -> 304.
	w := req(http.MethodGet, "/", "default", nil)
	if w.Code != http.StatusOK || w.Body.String() != "<h1>hello</h1>" {
		t.Fatalf("GET / = %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q", ct)
	}
	lastMod := w.Header().Get("Last-Modified")
	if lastMod == "" {
		t.Fatal("GET / missing Last-Modified")
	}

	w = req(http.MethodGet, "/", "default", map[string]string{"If-Modified-Since": lastMod})
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("conditional GET / = %d len=%d, want 304 empty", w.Code, w.Body.Len())
	}

	// HEAD returns headers without body, including MIME types not in Go's built-in table.
	for target, wantType := range map[string]string{
		"/manifest.json":   "application/json",
		"/app.webmanifest": "application/manifest+json",
		"/font.woff2":      "font/woff2",
	} {
		w = req(http.MethodHead, target, "default", nil)
		if w.Code != http.StatusOK || w.Body.Len() != 0 {
			t.Errorf("HEAD %s = %d len=%d", target, w.Code, w.Body.Len())
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, wantType) {
			t.Errorf("HEAD %s Content-Type = %q, want prefix %q", target, ct, wantType)
		}
	}

	// Nested directory serves its index.html.
	w = req(http.MethodGet, "/subdir", "default", nil)
	if w.Code != http.StatusOK || w.Body.String() != "<p>sub</p>" {
		t.Errorf("GET /subdir = %d %q", w.Code, w.Body.String())
	}

	// Directory without index.html, directory named index.html, and path through a regular file return 404.
	for _, target := range []string{"/empty", "/dirindex", "/missing.js", "/index.html/child", "/foo%00bar"} {
		w = req(http.MethodGet, target, "default", nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, w.Code)
		}
	}

	// HEAD 404 returns no body.
	for _, target := range []string{"/", "/missing.js"} {
		w = req(http.MethodHead, target, "nonexistent", nil)
		if w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Errorf("HEAD %s missing = %d len=%d, want 404 empty", target, w.Code, w.Body.Len())
		}
	}

	// Missing skin on / serves placeholder HTML.
	w = req(http.MethodGet, "/", "nonexistent", nil)
	if w.Code != http.StatusNotFound || w.Body.String() != noSkinFoundPlaceholder {
		t.Errorf("GET / missing skin = %d %q", w.Code, w.Body.String())
	}

	// Path traversal via URL or skin name cannot read files outside skins/<skin>.
	for _, tc := range []struct{ skin, target string }{
		{"default", "/../../secret.txt"},
		{"..", "/secret.txt"},
		{"../", "/secret.txt"},
		{"", "/default/index.html"},
		{".", "/default/index.html"},
	} {
		w = req(http.MethodGet, tc.target, tc.skin, nil)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "top-secret") {
			t.Errorf("traversal skin=%q target=%q = %d %q, want 404", tc.skin, tc.target, w.Code, w.Body.String())
		}
	}

	// Symlink loop triggers non-ENOENT open error -> 500 Internal Server Error.
	loopPath := filepath.Join(defaultDir, "loop.html")
	if err := os.Symlink(loopPath, loopPath); err == nil {
		w = req(http.MethodGet, "/loop.html", "default", nil)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("GET /loop.html = %d, want 500", w.Code)
		}
	}
}
