package e2e

import (
	"net/http"
	"testing"
)

// TestKeeneticPolicyNotExposedOnOpenWrt verifies that non-entware_kn builds do not
// register Keenetic policy endpoints and still start cleanly when config.yaml contains
// a keeneticPolicy block (for example, after copying a config from a Keenetic router).
func TestKeeneticPolicyNotExposedOnOpenWrt(t *testing.T) {
	StartDaemon(t, DaemonConfig{
		KeeneticPolicy: "{enabled: true, policyId: Policy0, mode: include}",
	})

	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/keenetic/policies"},
		{http.MethodGet, "/keenetic/policy"},
		{http.MethodPut, "/keenetic/policy"},
		{http.MethodGet, "/keenetic/token"},
		{http.MethodPut, "/keenetic/token"},
		{http.MethodDelete, "/keenetic/token"},
	} {
		if got := api.Status(t, tc.method, tc.path, nil); got != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 on openwrt build", tc.method, tc.path, got)
		}
	}
}

func TestKeeneticPolicyFiltering(t *testing.T) {
	t.Skip("requires entware_kn build and Keenetic RCI (http://127.0.0.1:79/rci/show/ip/policy); OpenWrt emulator builds the openwrt target without entware_kn")
}

func TestKeeneticRCIAuthToken(t *testing.T) {
	t.Skip("requires entware_kn build and Keenetic RCI (http://127.0.0.1:79/rci/); OpenWrt emulator builds the openwrt target without entware_kn")
}
