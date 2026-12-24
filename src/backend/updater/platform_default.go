//go:build !entware && !openwrt

package updater

const (
	installShell = "/bin/sh"
	initScript   = ""
)

func detectPlatform(target string) (suffix, manager string, isAPK, ok bool) {
	return "", "", false, false
}
