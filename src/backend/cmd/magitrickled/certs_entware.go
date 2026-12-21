//go:build entware

package main

import (
	"os"

	"magitrickle/constant"
)

// Go's crypto/x509 only searches /etc/ssl; Entware installs ca-bundle under /opt.
func init() {
	configureEntwareCertFile(constant.CertFile)
}

func configureEntwareCertFile(path string) {
	if os.Getenv("SSL_CERT_FILE") != "" {
		return
	}
	if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
		_ = os.Setenv("SSL_CERT_FILE", path)
	}
}
