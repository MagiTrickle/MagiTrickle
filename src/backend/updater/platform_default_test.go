//go:build !entware && !openwrt

package updater

import "testing"

func TestDetectPlatformDefault(t *testing.T) {
	if _, _, _, ok := detectPlatform("aarch64"); ok {
		t.Fatal("default platform should not support package detection")
	}
}
