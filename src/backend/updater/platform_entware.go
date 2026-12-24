//go:build entware

package updater

const (
	// Keenetic firmware /bin/sh drops positional arguments after -c; always use Entware's shell.
	installShell = "/opt/bin/sh"
	initScript   = "/opt/etc/init.d/S99magitrickle"
)

func detectPlatform(target string) (suffix, manager string, isAPK, ok bool) {
	if !targetRe.MatchString(target) {
		return "", "", false, false
	}
	return "entware_" + target + ".ipk", "/opt/bin/opkg", false, true
}
