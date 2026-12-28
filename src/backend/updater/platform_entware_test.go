//go:build entware

package updater

import "testing"

func TestDetectPlatformEntware(t *testing.T) {
	if _, _, _, ok := detectPlatform(""); ok {
		t.Error("empty target accepted")
	}
	if _, _, _, ok := detectPlatform("../evil"); ok {
		t.Error("invalid target accepted")
	}
	suffix, mgr, isAPK, ok := detectPlatform("aarch64-3.10_kn")
	if !ok || isAPK || suffix != "entware_aarch64-3.10_kn.ipk" || mgr != "/opt/bin/opkg" {
		t.Fatalf("detectPlatform = (%q, %q, %v, %v)", suffix, mgr, isAPK, ok)
	}
}
