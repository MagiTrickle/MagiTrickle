//go:build entware

package constant

const (
	AppConfigDir = "/opt/etc/magitrickle"
	AppShareDir  = "/opt/usr/share/magitrickle"
	AppStateDir  = "/opt/var/lib/magitrickle"
	PIDPath      = "/opt/var/run/magitrickle.pid"
	SockPath     = "/opt/var/run/magitrickle.sock"
	PasswdFile   = "/opt/etc/passwd"
	ShadowFile   = "/opt/etc/shadow"
	CertFile     = "/opt/etc/ssl/certs/ca-certificates.crt"
	DefaultLink  = "br0"
)
