//go:build entware

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigureEntwareCertFile(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "ca-certificates.crt")
	if err := os.WriteFile(bundle, []byte("-----BEGIN CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.crt")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("sets SSL_CERT_FILE when bundle exists", func(t *testing.T) {
		t.Setenv("SSL_CERT_FILE", "")
		configureEntwareCertFile(bundle)
		if got := os.Getenv("SSL_CERT_FILE"); got != bundle {
			t.Fatalf("SSL_CERT_FILE = %q, want %q", got, bundle)
		}
	})

	t.Run("respects existing SSL_CERT_FILE", func(t *testing.T) {
		t.Setenv("SSL_CERT_FILE", "/custom/ca.pem")
		configureEntwareCertFile(bundle)
		if got := os.Getenv("SSL_CERT_FILE"); got != "/custom/ca.pem" {
			t.Fatalf("SSL_CERT_FILE = %q, want /custom/ca.pem", got)
		}
	})

	t.Run("ignores missing, empty, or directory path", func(t *testing.T) {
		for _, p := range []string{filepath.Join(dir, "missing.crt"), empty, dir} {
			t.Setenv("SSL_CERT_FILE", "")
			configureEntwareCertFile(p)
			if got := os.Getenv("SSL_CERT_FILE"); got != "" {
				t.Errorf("path %q set SSL_CERT_FILE = %q, want empty", p, got)
			}
		}
	})
}
