package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"magitrickle/app"
	"magitrickle/models"
)

type apiStubApp struct {
	app.Main
	cfg    models.AppConfig
	groups []*models.Group
}

func (a apiStubApp) Config() models.AppConfig { return a.cfg }
func (a apiStubApp) Groups() []*models.Group  { return a.groups }

func freeLocalPort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	return port
}

func TestSetupHTTP(t *testing.T) {
	// Disabled HTTPWeb returns nil, nil.
	srv, err := SetupHTTP(context.Background(), apiStubApp{}, make(chan error, 1))
	if err != nil || srv != nil {
		t.Fatalf("disabled SetupHTTP = (%v, %v), want (nil, nil)", srv, err)
	}

	// Invalid listen address returns error.
	badCfg := models.AppConfig{
		HTTPWeb: models.AppConfigHTTPWeb{
			Enabled: true,
			Host:    models.AppConfigHTTPWebServer{Address: "256.256.256.256", Port: 80},
		},
	}
	if _, err := SetupHTTP(context.Background(), apiStubApp{cfg: badCfg}, make(chan error, 1)); err == nil {
		t.Fatal("SetupHTTP with invalid address succeeded")
	}

	// Enabled with Auth=true: /api/v1/auth is open, /api/v1/groups returns 401, static / returns 404 placeholder.
	port := freeLocalPort(t)
	cfg := models.AppConfig{
		HTTPWeb: models.AppConfigHTTPWeb{
			Enabled: true,
			Auth:    models.AppConfigAuth{Enabled: true},
			Host:    models.AppConfigHTTPWebServer{Address: "127.0.0.1", Port: port},
			Skin:    "nonexistent",
		},
	}
	errChan := make(chan error, 1)
	srv, err = SetupHTTP(context.Background(), apiStubApp{cfg: cfg}, errChan)
	if err != nil || srv == nil {
		t.Fatalf("SetupHTTP auth enabled = (%v, %v)", srv, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 2 * time.Second}

	resp, err := client.Get(base + "/api/v1/auth")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/auth = %v, %v", resp, err)
	}
	resp.Body.Close()

	resp, err = client.Get(base + "/api/v1/groups")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/groups with auth = %v, %v; want 401", resp, err)
	}
	resp.Body.Close()

	resp, err = client.Get(base + "/")
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET / = %v, %v; want 404", resp, err)
	}
	resp.Body.Close()

	// Auth disabled allows /api/v1/groups directly.
	port2 := freeLocalPort(t)
	cfg2 := cfg
	cfg2.HTTPWeb.Auth.Enabled = false
	cfg2.HTTPWeb.Host.Port = port2
	srv2, err := SetupHTTP(context.Background(), apiStubApp{cfg: cfg2}, make(chan error, 1))
	if err != nil {
		t.Fatalf("SetupHTTP auth disabled: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv2.Shutdown(ctx)
	})
	resp, err = client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/groups", port2))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/groups without auth = %v, %v; want 200", resp, err)
	}
	resp.Body.Close()
}

func TestSetupUnixSocket(t *testing.T) {
	old := sockPath
	t.Cleanup(func() { sockPath = old })

	// Unremovable directory at sockPath fails cleanly.
	nonEmptyDir := filepath.Join(t.TempDir(), "dir")
	if err := os.MkdirAll(filepath.Join(nonEmptyDir, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath = nonEmptyDir
	if _, err := SetupUnixSocket(context.Background(), apiStubApp{}, make(chan error, 1)); err == nil {
		t.Fatal("SetupUnixSocket on non-empty dir succeeded")
	}

	// Non-existent parent dir fails net.Listen.
	sockPath = filepath.Join(t.TempDir(), "missing", "mt.sock")
	if _, err := SetupUnixSocket(context.Background(), apiStubApp{}, make(chan error, 1)); err == nil {
		t.Fatal("SetupUnixSocket in missing dir succeeded")
	}

	// Replaces stale socket file and serves /api/v1/groups.
	sock := filepath.Join(t.TempDir(), "mt.sock")
	if err := os.WriteFile(sock, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	sockPath = sock

	srv, err := SetupUnixSocket(context.Background(), apiStubApp{}, make(chan error, 1))
	if err != nil {
		t.Fatalf("SetupUnixSocket: %v", err)
	}

	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
	resp, err := client.Get("http://unix/api/v1/groups")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET unix /api/v1/groups = %v, %v", resp, err)
	}
	resp.Body.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
