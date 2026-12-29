//go:build testing

package netfilterTools

import (
	"os"
	"testing"

	"magitrickle/utils/iptables"
)

func TestMain(m *testing.M) {
	restore := iptables.SetCommitRetryDelay(0)
	code := m.Run()
	restore()
	os.Exit(code)
}
