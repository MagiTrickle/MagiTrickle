//go:build openwrt

package constant

const (
	AppShareDir  = "/usr/share/magitrickle"
	AppStateDir  = "/etc/magitrickle/state"
	PIDPath      = "/var/run/magitrickle.pid"
	SockPath     = "/var/run/magitrickle.sock"
	PasswdFile   = "/etc/passwd"
	ShadowFile   = "/etc/shadow"
	DefaultLink  = "br-lan"
)
