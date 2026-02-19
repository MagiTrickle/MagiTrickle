package api_test

import (
	"testing"

	"magitrickle"
	"magitrickle/api"
	"magitrickle/config"
)

func TestSetupHTTPDisabledReturnsNilServer(t *testing.T) {
	a := magitrickle.New()
	enabled := false

	err := a.ImportConfig(config.Config{
		ConfigVersion: "0.1.3",
		App: &config.App{
			HTTPWeb: &config.HTTPWeb{
				Enabled: &enabled,
			},
		},
	})
	if err != nil {
		t.Fatalf("import config failed: %v", err)
	}

	srv, err := api.SetupHTTP(a, make(chan error, 1))
	if err != nil {
		t.Fatalf("setup http returned error: %v", err)
	}
	if srv != nil {
		t.Fatalf("expected nil server when HTTP disabled")
	}
}
