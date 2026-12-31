package netfilterTools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

func TestIsOwnIPSetMatchesOnlyAppNames(t *testing.T) {
	for name, want := range map[string]bool{
		"mt_0a1b2c3d-0_4":     true,
		"mt_0a1b2c3d-1_6":     true,
		"mt_0a1b2c3d_4":       true, // старый формат без слота
		"mt_sub-0a1b2c3d_6":   true, // старый формат подписок
		"mt_vpn_hosts":        false,
		"mt_0a1b2c3d-0":       false,
		"mt_0A1B2C3D-0_4":     false,
		"other_0a1b2c3d-0_4":  false,
		"mt_0a1b2c3d-0_4_bak": false,
	} {
		if got := isOwnIPSet(name, "mt_"); got != want {
			t.Errorf("isOwnIPSet(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIPSetRespectsEnabledFamilies(t *testing.T) {
	ipt4 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv4})
	ipt6 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv6})

	v4Only := (&Helper{IpsetPrefix: "mt_", IPTables4: ipt4}).IPSet("g1-0")
	if !v4Only.ipv4 || v4Only.ipv6 {
		t.Fatalf("v4Only families = (%v, %v), want (true, false)", v4Only.ipv4, v4Only.ipv6)
	}
	v4Only.enabled.Store(true)
	if err := v4Only.AddIPv6Subnet(IPv6Subnet{Address: [16]byte{1}}, nil); err != nil {
		t.Fatalf("AddIPv6Subnet on v4-only set = %v, want nil", err)
	}

	v6Only := (&Helper{IpsetPrefix: "mt_", IPTables6: ipt6}).IPSet("g1-1")
	if v6Only.ipv4 || !v6Only.ipv6 {
		t.Fatalf("v6Only families = (%v, %v), want (false, true)", v6Only.ipv4, v6Only.ipv6)
	}
	v6Only.enabled.Store(true)
	if err := v6Only.AddIPv4Subnet(IPv4Subnet{Address: [4]byte{1}}, nil); err != nil {
		t.Fatalf("AddIPv4Subnet on v6-only set = %v, want nil", err)
	}

	if err := v4Only.Swap(v6Only); err == nil {
		t.Fatal("Swap with mismatched families = nil, want error")
	}
}

func TestEncodeIpsetAddAndZeroAllocs(t *testing.T) {
	entries := []ipsetBatchEntry{
		{ip: []byte{10, 0, 0, 0}, cidr: 8, timeout: 0},
		{ip: []byte{1, 1, 1, 1}, cidr: 0, timeout: 3600},
	}
	raw := encodeIpsetBatchAdd(nil, 7, "mt_test-0_4", nl.IPSET_ATTR_IPADDR_IPV4, entries)

	wantType := uint16(nl.IPSET_CMD_ADD | (unix.NFNL_SUBSYS_IPSET << 8))
	if gotLen := binary.NativeEndian.Uint32(raw[0:4]); int(gotLen) != len(raw) {
		t.Fatalf("nlmsg_len = %d, want %d", gotLen, len(raw))
	}
	if gotType := binary.NativeEndian.Uint16(raw[4:6]); gotType != wantType {
		t.Fatalf("msg type = %#x, want %#x", gotType, wantType)
	}
	flags := binary.NativeEndian.Uint16(raw[6:8])
	if flags&unix.NLM_F_EXCL != 0 {
		t.Fatalf("unexpected NLM_F_EXCL in replace batch flags: %#x", flags)
	}
	if flags&unix.NLM_F_ACK == 0 {
		t.Fatalf("missing NLM_F_ACK in flags: %#x", flags)
	}
	if !bytes.Contains(raw, []byte("mt_test-0_4\x00")) {
		t.Fatal("serialized request missing set name")
	}
	adtHdr := make([]byte, 2)
	binary.NativeEndian.PutUint16(adtHdr, uint16(nl.IPSET_ATTR_ADT|nl.NLA_F_NESTED))
	if !bytes.Contains(raw[unix.SizeofNlMsghdr:], adtHdr) {
		t.Fatal("serialized request missing IPSET_ATTR_ADT attribute")
	}
	timeoutBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(timeoutBytes, 3600)
	if !bytes.Contains(raw[unix.SizeofNlMsghdr:], timeoutBytes) {
		t.Fatal("serialized request missing entry timeout")
	}

	single := encodeIpsetSingleAdd(nil, 8, "mt_test-0_4", nl.IPSET_ATTR_IPADDR_IPV4, []byte{1, 1, 1, 1}, 0, 3600)
	if gotLen := binary.NativeEndian.Uint32(single[0:4]); int(gotLen) != len(single) {
		t.Fatalf("single nlmsg_len = %d, want %d", gotLen, len(single))
	}
	if !bytes.Contains(single[unix.SizeofNlMsghdr:], timeoutBytes) {
		t.Fatal("single add missing timeout")
	}

	buf := make([]byte, 0, 512)
	ip4 := []byte{1, 1, 1, 1}
	if allocs := testing.AllocsPerRun(100, func() {
		buf = encodeIpsetSingleAdd(buf[:0], 1, "mt_test-0_4", nl.IPSET_ATTR_IPADDR_IPV4, ip4, 0, 3600)
	}); allocs != 0 {
		t.Fatalf("encodeIpsetSingleAdd allocs = %v, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		buf = encodeIpsetBatchAdd(buf[:0], 2, "mt_test-0_4", nl.IPSET_ATTR_IPADDR_IPV4, entries)
	}); allocs != 0 {
		t.Fatalf("encodeIpsetBatchAdd allocs = %v, want 0", allocs)
	}
}

func TestParseNetlinkAck(t *testing.T) {
	makeErrMsg := func(seq, pid uint32, errno int32) []byte {
		b := make([]byte, 20)
		binary.NativeEndian.PutUint32(b[0:4], 20)
		binary.NativeEndian.PutUint16(b[4:6], unix.NLMSG_ERROR)
		binary.NativeEndian.PutUint32(b[8:12], seq)
		binary.NativeEndian.PutUint32(b[12:16], pid)
		binary.NativeEndian.PutUint32(b[16:20], uint32(errno))
		return b
	}

	// Stale seq followed by matching OK ACK.
	combined := append(makeErrMsg(1, 42, -int32(unix.EEXIST)), makeErrMsg(2, 42, 0)...)
	if done, err := parseNetlinkAck(combined, 2, 42); !done || err != nil {
		t.Fatalf("matching ACK after stale msg = (%v, %v), want (true, nil)", done, err)
	}
	if done, err := parseNetlinkAck(makeErrMsg(1, 42, 0), 2, 42); done || err != nil {
		t.Fatalf("wrong seq = (%v, %v), want (false, nil)", done, err)
	}
	if done, err := parseNetlinkAck(makeErrMsg(3, 42, -int32(unix.ENOENT)), 3, 42); !done || !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("ENOENT ack = (%v, %v), want (true, ENOENT)", done, err)
	}
	if done, err := parseNetlinkAck(makeErrMsg(4, 42, -int32(nl.IPSET_ERR_EXIST)), 4, 42); !done || !errors.Is(err, nl.IPSetError(nl.IPSET_ERR_EXIST)) {
		t.Fatalf("IPSET_ERR_EXIST ack = (%v, %v), want (true, IPSET_ERR_EXIST)", done, err)
	}
	// Truncated NLMSG_ERROR (large echoed request cut off) must still decode errno.
	truncated := makeErrMsg(5, 42, -int32(nl.IPSET_ERR_EXIST))
	binary.NativeEndian.PutUint32(truncated[0:4], 13408)
	if done, err := parseNetlinkAck(truncated, 5, 42); !done || !errors.Is(err, nl.IPSetError(nl.IPSET_ERR_EXIST)) {
		t.Fatalf("truncated NLMSG_ERROR = (%v, %v), want (true, IPSET_ERR_EXIST)", done, err)
	}
}

func TestIPSetSeenPruneAmortized(t *testing.T) {
	var seen ipsetSeen[IPv4Subnet]
	for i := range ipsetCacheHardMax {
		seen.record(IPv4Subnet{Address: [4]byte{10, byte(i >> 8), byte(i), 0}, CIDR: 24}, 0, 100)
	}
	if len(seen.entries) != ipsetCacheHardMax || seen.nextPruneAt != ipsetCacheHardMax {
		t.Fatalf("at hard max: len=%d nextPruneAt=%d", len(seen.entries), seen.nextPruneAt)
	}
	// Next insert past hard max with no expired entries clears the cache and resets the threshold.
	seen.record(IPv4Subnet{Address: [4]byte{10, 255, 255, 0}, CIDR: 24}, 0, 100)
	if len(seen.entries) != 1 || seen.nextPruneAt != ipsetCachePruneAt {
		t.Fatalf("after hard max clear: len=%d nextPruneAt=%d", len(seen.entries), seen.nextPruneAt)
	}

	// Trickle expiry at hard max (only 1 expired) must still clear rather than rescanning on every insert.
	seen.reset()
	seen.record(IPv4Subnet{Address: [4]byte{192, 0, 2, 1}}, 10, 100)
	for i := range ipsetCacheHardMax - 1 {
		seen.record(IPv4Subnet{Address: [4]byte{10, byte(i >> 8), byte(i), 0}, CIDR: 24}, 0, 100)
	}
	seen.record(IPv4Subnet{Address: [4]byte{198, 51, 100, 1}}, 60, 200)
	if len(seen.entries) != 1 || seen.nextPruneAt != ipsetCachePruneAt {
		t.Fatalf("after trickle expiry at hard max: len=%d nextPruneAt=%d", len(seen.entries), seen.nextPruneAt)
	}

	// Expired timed entries are pruned without clearing the fresh entry.
	seen.reset()
	for i := range ipsetCachePruneAt {
		seen.record(IPv4Subnet{Address: [4]byte{192, 0, byte(i >> 8), byte(i)}}, 10, 100)
	}
	seen.record(IPv4Subnet{Address: [4]byte{198, 51, 100, 1}}, 60, 200)
	if len(seen.entries) != 1 {
		t.Fatalf("after pruning expired entries: len=%d, want 1", len(seen.entries))
	}
}

func TestIPSetTTLDeduplication(t *testing.T) {
	now := int64(100)
	s := &IPSet{ipsetName: "mt_test-0", ipv4: true, nowFn: func() int64 { return now }}
	s.enabled.Store(true)

	h1 := IPv4Subnet{Address: [4]byte{1, 1, 1, 1}}
	h2 := IPv4Subnet{Address: [4]byte{2, 2, 2, 2}}
	var batches [][]ipsetBatchEntry
	var singles []IPv4Subnet
	runBatch := func(entries []IPv4Entry) error {
		return addEntriesBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, entries, &s.seen4,
			func(e *IPv4Entry) (IPv4Subnet, []byte, uint8, uint32) {
				return e.Subnet, e.Subnet.Address[:], e.Subnet.CIDR, e.Timeout
			},
			func(_ string, _ int, enc []ipsetBatchEntry) error {
				cp := append([]ipsetBatchEntry(nil), enc...)
				batches = append(batches, cp)
				return nil
			},
			func(sub IPv4Subnet, _ IPSetTimeout) error {
				singles = append(singles, sub)
				return nil
			},
		)
	}

	// First batch writes both entries in one batch call.
	if err := runBatch([]IPv4Entry{{Subnet: h1, Timeout: 3660}, {Subnet: h2, Timeout: 3660}}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(batches[0]) != 2 || len(singles) != 0 {
		t.Fatalf("initial batch: batches=%d singles=%d", len(batches), len(singles))
	}

	// Immediate repeat (within 60s refresh window) is completely skipped.
	now = 120
	if err := runBatch([]IPv4Entry{{Subnet: h1, Timeout: 3660}, {Subnet: h2, Timeout: 3660}}); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || len(singles) != 0 {
		t.Fatalf("fresh repeat should skip kernel writes: batches=%d singles=%d", len(batches), len(singles))
	}

	// Much longer TTL refreshes immediately (only h1 -> single add).
	if err := runBatch([]IPv4Entry{{Subnet: h1, Timeout: 7200}, {Subnet: h2, Timeout: 3660}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 1 || singles[0] != h1 {
		t.Fatalf("longer TTL should refresh h1 via single add: singles=%v", singles)
	}

	// After 60s elapsed since h2 was added at t=100, h2 refreshes while h1 (added at t=120) stays cached.
	now = 160
	if err := runBatch([]IPv4Entry{{Subnet: h1, Timeout: 7200}, {Subnet: h2, Timeout: 3660}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 2 || singles[1] != h2 {
		t.Fatalf("after 60s h2 should refresh: singles=%v", singles)
	}

	// Shorter TTL does not overwrite a longer fresh entry.
	now = 165
	if err := runBatch([]IPv4Entry{{Subnet: h2, Timeout: 120}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 2 {
		t.Fatalf("shorter TTL should not refresh longer cached entry: singles=%v", singles)
	}

	// Permanent promotion (timeout=0) must write even while timed entry is fresh, then repeat permanent skips.
	if err := runBatch([]IPv4Entry{{Subnet: h2, Timeout: 0}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 3 || singles[2] != h2 {
		t.Fatalf("permanent promotion must write: singles=%v", singles)
	}
	if err := runBatch([]IPv4Entry{{Subnet: h2, Timeout: 0}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 3 {
		t.Fatalf("repeat permanent must skip: singles=%v", singles)
	}

	// Resetting seen cache forces next add to hit kernel.
	s.seen4.reset()
	if err := runBatch([]IPv4Entry{{Subnet: h2, Timeout: 3660}}); err != nil {
		t.Fatal(err)
	}
	if len(singles) != 4 {
		t.Fatalf("after cache reset must write: singles=%v", singles)
	}
}

func TestAddSubnetsBatchChunkingAndFallback(t *testing.T) {
	makeSet := func() *IPSet {
		s := &IPSet{ipsetName: "mt_test-0", ipv4: true}
		s.enabled.Store(true)
		return s
	}
	makeWant := func(n int) map[IPv4Subnet]IPSetTimeout {
		want := make(map[IPv4Subnet]IPSetTimeout, n)
		for i := range n {
			want[IPv4Subnet{Address: [4]byte{10, byte(i >> 8), byte(i), 1}}] = nil
		}
		return want
	}
	extract := func(s *IPv4Subnet) ([]byte, uint8) { return s.Address[:], s.CIDR }

	// 256 entries -> 1 batch; 257 entries -> 2 batches (256 + 1), zero per-entry fallbacks.
	for _, tc := range []struct {
		count     int
		wantCalls []int
	}{
		{256, []int{256}},
		{257, []int{256, 1}},
	} {
		var sizes []int
		fallbacks := 0
		err := addSubnetsBatch(makeSet(), "_4", nl.IPSET_ATTR_IPADDR_IPV4, makeWant(tc.count), nil, extract,
			func(_ string, _ int, entries []ipsetBatchEntry) error {
				sizes = append(sizes, len(entries))
				return nil
			},
			func(IPv4Subnet, IPSetTimeout) error {
				fallbacks++
				return nil
			},
		)
		if err != nil {
			t.Fatalf("count=%d err = %v", tc.count, err)
		}
		if len(sizes) != len(tc.wantCalls) || fallbacks != 0 {
			t.Fatalf("count=%d sizes=%v fallbacks=%d, want %v and 0", tc.count, sizes, fallbacks, tc.wantCalls)
		}
		for i, want := range tc.wantCalls {
			if sizes[i] != want {
				t.Fatalf("count=%d chunk[%d]=%d, want %d", tc.count, i, sizes[i], want)
			}
		}
	}

	// Failing first batch falls back to per-entry for that chunk, keeps batching the second chunk, and aggregates errors.
	batchCalls := 0
	added := make(map[IPv4Subnet]bool)
	failCount := 0
	err := addSubnetsBatch(makeSet(), "_4", nl.IPSET_ATTR_IPADDR_IPV4, makeWant(257), nil, extract,
		func(_ string, _ int, entries []ipsetBatchEntry) error {
			batchCalls++
			if batchCalls == 1 {
				return errors.New("simulated batch error")
			}
			for _, e := range entries {
				added[IPv4Subnet{Address: [4]byte(e.ip), CIDR: e.cidr}] = true
			}
			return nil
		},
		func(s IPv4Subnet, _ IPSetTimeout) error {
			if failCount < 2 {
				failCount++
				return errors.New("bad entry")
			}
			added[s] = true
			return nil
		},
	)
	if batchCalls != 2 {
		t.Fatalf("batchCalls = %d, want 2", batchCalls)
	}
	if len(added) != 255 {
		t.Fatalf("added = %d entries, want 255 (257 minus 2 per-entry failures)", len(added))
	}
	if err == nil || !strings.Contains(err.Error(), "and 1 more") {
		t.Fatalf("err = %v, want aggregated error with 'and 1 more'", err)
	}
}

// TestIPSetBatchAddKernel checks IPSET_ATTR_ADT batches and the per-entry fallback against the real kernel.
// Needs root and the ip_set_hash_net module: sudo go test -run TestIPSetBatchAddKernel ./utils/netfilterTools
func TestIPSetBatchAddKernel(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	nh := &Helper{}
	nh.initNetlink()
	t.Cleanup(nh.Close)
	s := &IPSet{nh: nh, ipsetName: fmt.Sprintf("mt_kt%d", os.Getpid()), ipv4: true, ipv6: true}
	if err := s.Enable(); err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			t.Skipf("requires CAP_NET_ADMIN: %v", err)
		}
		t.Fatalf("failed to enable temporary ipset: %v", err)
	}
	t.Cleanup(func() { _ = s.Disable() })

	ttl := uint32(600)
	// Чётные — постоянные подсети, нечётные — хосты с таймаутом.
	v4 := make(map[IPv4Subnet]IPSetTimeout)
	v6 := make(map[IPv6Subnet]IPSetTimeout)
	for i := range 257 {
		hi, lo := byte(i>>8), byte(i)
		if i%2 == 0 {
			v4[IPv4Subnet{Address: [4]byte{10, hi, lo, 0}, CIDR: 24}] = nil
			v6[IPv6Subnet{Address: [16]byte{0x20, 0x01, 0x0d, 0xb8, hi, lo}, CIDR: 64}] = nil
		} else {
			v4[IPv4Subnet{Address: [4]byte{10, hi, lo, 1}}] = &ttl
			v6[IPv6Subnet{Address: [16]byte{0x20, 0x01, 0x0d, 0xb8, 0xff, 0xff, 14: hi, 15: lo}}] = &ttl
		}
	}

	// 256 записей — один пакет; 257 — два (256 + 1), первые 256 уже в наборе.
	first256 := make(map[IPv4Subnet]IPSetTimeout)
	for subnet, timeout := range v4 {
		if len(first256) == 256 {
			break
		}
		first256[subnet] = timeout
	}
	if err := addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, first256, &s.seen4,
		func(x *IPv4Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv4Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv4 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv4 batch add (256): %v", err)
	}
	got4, err := listKernelIPv4(s.ipsetName + "_4")
	checkKernelSet(t, got4, err, first256)

	if err := addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, v4, &s.seen4,
		func(x *IPv4Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv4Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv4 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv4 batch add (257): %v", err)
	}
	got4, err = listKernelIPv4(s.ipsetName + "_4")
	checkKernelSet(t, got4, err, v4)

	if err := addSubnetsBatch(s, "_6", nl.IPSET_ATTR_IPADDR_IPV6, v6, &s.seen6,
		func(x *IPv6Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv6Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv6 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv6 batch add (257): %v", err)
	}
	got6, err := listKernelIPv6(s.ipsetName + "_6")
	checkKernelSet(t, got6, err, v6)

	// Сбой пакета: записи всё равно добавляются по одной.
	fallback := map[IPv4Subnet]IPSetTimeout{
		{Address: [4]byte{192, 0, 2, 0}, CIDR: 24}: nil,
		{Address: [4]byte{198, 51, 100, 7}}:        &ttl,
	}
	err = addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, fallback, &s.seen4,
		func(x *IPv4Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		func(string, int, []ipsetBatchEntry) error { return errors.New("simulated batch error") },
		s.addIPv4SubnetLocked,
	)
	if err != nil {
		t.Fatalf("fallback add: %v", err)
	}
	for subnet, timeout := range fallback {
		v4[subnet] = timeout
	}
	got4, err = listKernelIPv4(s.ipsetName + "_4")
	checkKernelSet(t, got4, err, v4)
}

func listKernelIPv4(name string) (map[IPv4Subnet]IPSetTimeout, error) {
	list, err := netlink.IpsetList(name)
	if err != nil {
		return nil, err
	}
	out := make(map[IPv4Subnet]IPSetTimeout, len(list.Entries))
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv4len {
			continue
		}
		cidr := entry.CIDR
		if cidr == 32 {
			cidr = 0
		}
		var timeout IPSetTimeout
		if entry.Timeout != nil && *entry.Timeout != 0 {
			timeout = entry.Timeout
		}
		out[IPv4Subnet{Address: [4]byte(entry.IP), CIDR: cidr}] = timeout
	}
	return out, nil
}

func listKernelIPv6(name string) (map[IPv6Subnet]IPSetTimeout, error) {
	list, err := netlink.IpsetList(name)
	if err != nil {
		return nil, err
	}
	out := make(map[IPv6Subnet]IPSetTimeout, len(list.Entries))
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv6len {
			continue
		}
		cidr := entry.CIDR
		if cidr == 128 {
			cidr = 0
		}
		var timeout IPSetTimeout
		if entry.Timeout != nil && *entry.Timeout != 0 {
			timeout = entry.Timeout
		}
		out[IPv6Subnet{Address: [16]byte(entry.IP), CIDR: cidr}] = timeout
	}
	return out, nil
}

func checkKernelSet[S comparable](t *testing.T, got map[S]IPSetTimeout, err error, want map[S]IPSetTimeout) {
	t.Helper()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("kernel set has %d entries, want %d", len(got), len(want))
	}
	for subnet, wantTTL := range want {
		gotTTL, ok := got[subnet]
		switch {
		case !ok:
			t.Fatalf("%v missing in kernel set", subnet)
		case wantTTL == nil && gotTTL != nil:
			t.Fatalf("%v timeout = %d, want permanent", subnet, *gotTTL)
		case wantTTL != nil && (gotTTL == nil || *gotTTL == 0 || *gotTTL > *wantTTL):
			t.Fatalf("%v timeout = %v, want (0, %d]", subnet, gotTTL, *wantTTL)
		}
	}
}
