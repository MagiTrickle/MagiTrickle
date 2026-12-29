//go:build openwrt

package updater

import (
	"strings"
	"testing"
)

func TestDetectPlatformOpenWrt(t *testing.T) {
	if _, _, _, ok := detectPlatform(""); ok {
		t.Error("empty target accepted")
	}
	if _, _, _, ok := detectPlatform("BAD/TARGET"); ok {
		t.Error("invalid target accepted")
	}
	suffix, mgr, _, ok := detectPlatform("aarch64_cortex-a53")
	if !ok || !strings.HasPrefix(suffix, "openwrt_aarch64_cortex-a53.") || mgr == "" {
		t.Fatalf("detectPlatform = (%q, %q, %v)", suffix, mgr, ok)
	}
}
