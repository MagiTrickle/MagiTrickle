//go:build testing && entware_kn

package netfilterTools

import (
	"os"
	"path/filepath"
	"testing"

	"magitrickle/utils/iptables"
)

func TestRawOutKeeneticHelpers(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tables")
	if err := os.WriteFile(p, []byte("filter\nmangle\nraw_out\nnat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !procHasTable(p, "raw_out") {
		t.Error("procHasTable did not find raw_out")
	}
	if procHasTable(p, "nonexistent") {
		t.Error("procHasTable found nonexistent table")
	}
	if procHasTable(filepath.Join(dir, "missing"), "raw_out") {
		t.Error("procHasTable returned true for missing file")
	}

	fake4 := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt4 := iptables.NewIPTables(fake4)
	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt4}
	nh.initRawOut()
	if !nh.HasRawOut(iptables.ProtocolIPv4) || !nh.hasAnyRawOut() {
		t.Error("initRawOut did not enable raw_out when Probe succeeded")
	}
	if nh.HasRawOut(iptables.ProtocolIPv6) {
		t.Error("HasRawOut(v6) should be false when IPTables6 is nil")
	}
	var nilHelper *Helper
	if nilHelper.HasRawOut(iptables.ProtocolIPv4) {
		t.Error("nil Helper.HasRawOut returned true")
	}
}
