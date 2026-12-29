package netfilterTools

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

var (
	dscpModuleReady atomic.Bool
	dscpModuleMu    sync.Mutex
)

// ensureDSCPModule loads xt_dscp.ko on kernels where it is shipped as a loadable module
// without autoload or modprobe (notably KeeneticOS). Failures are logged and ignored so
// iptables-nft or built-in kernel support continue to work, while real missing-module
// failures are surfaced by iptables-restore.
func ensureDSCPModule() {
	if dscpModuleReady.Load() {
		return
	}
	dscpModuleMu.Lock()
	defer dscpModuleMu.Unlock()
	if dscpModuleReady.Load() {
		return
	}
	if kernelHasDSCPMatch("/proc/modules", "/proc/net/ip_tables_matches", "/proc/net/ip6_tables_matches") {
		dscpModuleReady.Store(true)
		return
	}
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		log.Debug().Err(err).Msg("uname failed while probing xt_dscp")
		return
	}
	release := unix.ByteSliceToString(uts.Release[:])
	if loadKernelModule(dscpModulePaths(release), os.ReadFile, unix.InitModule) {
		dscpModuleReady.Store(true)
	}
}

func dscpModulePaths(release string) []string {
	base := filepath.Join("/lib/modules", release)
	return []string{
		filepath.Join(base, "xt_dscp.ko"),
		filepath.Join(base, "kernel", "net", "netfilter", "xt_dscp.ko"),
	}
}

func kernelHasDSCPMatch(procModules string, procMatches ...string) bool {
	if data, err := os.ReadFile(procModules); err == nil && procModulesHas(data, "xt_dscp") {
		return true
	}
	for _, path := range procMatches {
		if data, err := os.ReadFile(path); err == nil && procLinesHas(data, "dscp") {
			return true
		}
	}
	return false
}

func procModulesHas(data []byte, name string) bool {
	prefix := []byte(name + " ")
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if bytes.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func procLinesHas(data []byte, name string) bool {
	want := []byte(name)
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if bytes.Equal(bytes.TrimSpace(line), want) {
			return true
		}
	}
	return false
}

func loadKernelModule(paths []string, readFile func(string) ([]byte, error), initModule func([]byte, string) error) bool {
	for _, path := range paths {
		data, err := readFile(path)
		if err != nil {
			continue
		}
		err = initModule(data, "")
		if err == nil {
			log.Info().Str("module", path).Msg("loaded xt_dscp kernel module")
			return true
		}
		if errors.Is(err, unix.EEXIST) {
			return true
		}
		log.Warn().Err(err).Str("module", path).Msg("failed to load xt_dscp kernel module")
	}
	return false
}
