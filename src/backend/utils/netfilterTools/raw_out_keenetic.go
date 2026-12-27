//go:build entware_kn

package netfilterTools

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

// initRawOut loads Keenetic's iptable_raw / ip6table_raw kernel modules (which register
// the raw_out POSTROUTING table) when not already loaded, and enables the egress guard
// for every IP family where the table probes cleanly.
func (nh *Helper) initRawOut() {
	loadRawOutModules(nh.IPTables4 != nil, nh.IPTables6 != nil)
	for _, ipt := range nh.Enabled() {
		if err := ipt.Probe("raw_out"); err == nil {
			nh.rawOut[ipt.Proto()] = true
			log.Info().Int("proto", int(ipt.Proto())).Msg("raw_out table available, enabling egress leak guard")
		}
	}
}

func loadRawOutModules(v4, v6 bool) {
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		return
	}
	release := string(bytes.TrimRight(uts.Release[:], "\x00"))
	modDir := filepath.Join("/lib/modules", release)

	if v4 && !procHasTable("/proc/net/ip_tables_names", "raw_out") {
		insmodBestEffort(filepath.Join(modDir, "iptable_raw.ko"))
	}
	if v6 && !procHasTable("/proc/net/ip6_tables_names", "raw_out") {
		insmodBestEffort(filepath.Join(modDir, "ip6table_raw.ko"))
	}
}

func procHasTable(path, table string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if string(bytes.TrimSpace(line)) == table {
			return true
		}
	}
	return false
}

func insmodBestEffort(modulePath string) {
	if _, err := os.Stat(modulePath); err != nil {
		return
	}
	if out, err := exec.Command("insmod", modulePath).CombinedOutput(); err != nil {
		log.Debug().Err(err).Str("module", modulePath).Str("output", string(bytes.TrimSpace(out))).Msg("failed to load raw_out kernel module")
	}
}
