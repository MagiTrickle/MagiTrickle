//go:build entware

// socket_entware.go
package api

func init() {
	SocketPath = "/opt/var/run/magitrickle.sock"
}
