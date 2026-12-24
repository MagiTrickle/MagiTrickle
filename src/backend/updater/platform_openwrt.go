//go:build openwrt

package updater

const (
	installShell = "/bin/sh"
	initScript   = "/etc/init.d/magitrickle"
)

func detectPlatform(target string) (suffix, manager string, isAPK, ok bool) {
	if !targetRe.MatchString(target) {
		return "", "", false, false
	}
	for _, apk := range []string{"/sbin/apk", "/usr/bin/apk"} {
		if isExecutable(apk) {
			return "openwrt_" + target + ".apk", apk, true, true
		}
	}
	for _, opkg := range []string{"/bin/opkg", "/usr/bin/opkg"} {
		if isExecutable(opkg) {
			return "openwrt_" + target + ".ipk", opkg, false, true
		}
	}
	return "openwrt_" + target + ".ipk", "/bin/opkg", false, true
}
