package netfilterTools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

func TestHostCIDRMatchesWrittenHost(t *testing.T) {
	cases := []struct{ cidr, bits, want uint8 }{
		{32, 32, 0},   // хост, прочитанный из ядра
		{0, 32, 0},    // хост, если ядро маску не вернуло
		{24, 32, 24},  // подсеть не трогаем
		{128, 128, 0}, // хост IPv6
		{64, 128, 64},
	}
	for _, c := range cases {
		if got := hostCIDR(c.cidr, c.bits); got != c.want {
			t.Errorf("hostCIDR(%d, %d) = %d, want %d", c.cidr, c.bits, got, c.want)
		}
	}
}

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
	if err := v4Only.DelIPv6Subnet(IPv6Subnet{Address: [16]byte{1}}); err != nil {
		t.Fatalf("DelIPv6Subnet on v4-only set = %v, want nil", err)
	}
	if list, err := v4Only.ListIPv6Subnets(); err != nil || list != nil {
		t.Fatalf("ListIPv6Subnets on v4-only set = (%v, %v), want (nil, nil)", list, err)
	}

	v6Only := (&Helper{IpsetPrefix: "mt_", IPTables6: ipt6}).IPSet("g1-1")
	if v6Only.ipv4 || !v6Only.ipv6 {
		t.Fatalf("v6Only families = (%v, %v), want (false, true)", v6Only.ipv4, v6Only.ipv6)
	}
	v6Only.enabled.Store(true)
	if err := v6Only.AddIPv4Subnet(IPv4Subnet{Address: [4]byte{1}}, nil); err != nil {
		t.Fatalf("AddIPv4Subnet on v6-only set = %v, want nil", err)
	}
	if err := v6Only.DelIPv4Subnet(IPv4Subnet{Address: [4]byte{1}}); err != nil {
		t.Fatalf("DelIPv4Subnet on v6-only set = %v, want nil", err)
	}
	if list, err := v6Only.ListIPv4Subnets(); err != nil || list != nil {
		t.Fatalf("ListIPv4Subnets on v6-only set = (%v, %v), want (nil, nil)", list, err)
	}

	if err := v4Only.Swap(v6Only); err == nil {
		t.Fatal("Swap with mismatched families = nil, want error")
	}
}

func TestBuildIpsetBatchAddRequest(t *testing.T) {
	entries := []ipsetBatchEntry{
		{ip: []byte{10, 0, 0, 0}, cidr: 8, timeout: 0},
		{ip: []byte{1, 1, 1, 1}, cidr: 0, timeout: 3600},
	}
	req := buildIpsetBatchAddRequest("mt_test-0_4", nl.IPSET_ATTR_IPADDR_IPV4, entries, nil)
	raw := req.Serialize()

	wantType := uint16(nl.IPSET_CMD_ADD | (unix.NFNL_SUBSYS_IPSET << 8))
	if req.Type != wantType {
		t.Fatalf("msg type = %#x, want %#x", req.Type, wantType)
	}
	if req.Flags&unix.NLM_F_EXCL != 0 {
		t.Fatalf("unexpected NLM_F_EXCL in replace batch flags: %#x", req.Flags)
	}
	if req.Flags&unix.NLM_F_ACK == 0 {
		t.Fatalf("missing NLM_F_ACK in flags: %#x", req.Flags)
	}
	if !bytes.Contains(raw, []byte("mt_test-0_4\x00")) {
		t.Fatal("serialized request missing set name")
	}
	// Verify IPSET_ATTR_ADT nested attribute is present in serialized payload.
	adtHdr := make([]byte, 2)
	nl.NativeEndian().PutUint16(adtHdr, uint16(nl.IPSET_ATTR_ADT|nl.NLA_F_NESTED))
	if !bytes.Contains(raw[unix.SizeofNlMsghdr:], adtHdr) {
		t.Fatal("serialized request missing IPSET_ATTR_ADT attribute")
	}
	// Verify 3600s timeout (network byte order) is present.
	timeoutBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(timeoutBytes, 3600)
	if !bytes.Contains(raw[unix.SizeofNlMsghdr:], timeoutBytes) {
		t.Fatal("serialized request missing entry timeout")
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
		err := addSubnetsBatch(makeSet(), "_4", nl.IPSET_ATTR_IPADDR_IPV4, makeWant(tc.count), extract,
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
	err := addSubnetsBatch(makeSet(), "_4", nl.IPSET_ATTR_IPADDR_IPV4, makeWant(257), extract,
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
	if err := addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, first256,
		func(x *IPv4Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv4Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv4 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv4 batch add (256): %v", err)
	}
	got4, err := s.ListIPv4Subnets()
	checkKernelSet(t, got4, err, first256)

	if err := addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, v4,
		func(x *IPv4Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv4Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv4 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv4 batch add (257): %v", err)
	}
	got4, err = s.ListIPv4Subnets()
	checkKernelSet(t, got4, err, v4)

	if err := addSubnetsBatch(s, "_6", nl.IPSET_ATTR_IPADDR_IPV6, v6,
		func(x *IPv6Subnet) ([]byte, uint8) { return x.Address[:], x.CIDR },
		s.execIpsetBatchAdd,
		func(x IPv6Subnet, _ IPSetTimeout) error {
			return fmt.Errorf("unexpected IPv6 per-entry fallback for %v", x)
		},
	); err != nil {
		t.Fatalf("IPv6 batch add (257): %v", err)
	}
	got6, err := s.ListIPv6Subnets()
	checkKernelSet(t, got6, err, v6)

	// Сбой пакета: записи всё равно добавляются по одной.
	fallback := map[IPv4Subnet]IPSetTimeout{
		{Address: [4]byte{192, 0, 2, 0}, CIDR: 24}: nil,
		{Address: [4]byte{198, 51, 100, 7}}:        &ttl,
	}
	err = addSubnetsBatch(s, "_4", nl.IPSET_ATTR_IPADDR_IPV4, fallback,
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
	got4, err = s.ListIPv4Subnets()
	checkKernelSet(t, got4, err, v4)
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
