package netfilterTools

import (
	"encoding/binary"
	"errors"
	"math"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIPSetPureHelpersAndNetlinkAckEdgeCases(t *testing.T) {
	// IPv6Subnet.String() host & CIDR
	v6Host := IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 1}}
	if s := v6Host.String(); s == "" || s[len(s)-2] == '/' {
		t.Errorf("v6Host.String() = %q", s)
	}
	v6Net := IPv6Subnet{Address: [16]byte{0x20, 0x01}, CIDR: 64}
	if s := v6Net.String(); s[len(s)-3:] != "/64" {
		t.Errorf("v6Net.String() = %q", s)
	}

	// Disabled / empty AddIPv4Batch & AddIPv6Batch are safe no-ops
	s := &IPSet{ipsetName: "mt_x", ipv4: true, ipv6: true}
	if s.ipsetName != "mt_x" || s.maxElem() != defaultIPSetMaxElem {
		t.Fatalf("ipsetName=%q maxElem=%d", s.ipsetName, s.maxElem())
	}
	if err := s.AddIPv4Batch(nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIPv6Batch(nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIPv4Batch([]IPv4Entry{{Subnet: IPv4Subnet{Address: [4]byte{1, 1, 1, 1}}, Timeout: 60}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIPv6Batch([]IPv6Entry{{Subnet: v6Host, Timeout: 60}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIPv4Batch([]IPv4Entry{{Subnet: IPv4Subnet{Address: [4]byte{1, 1, 1, 1}}}, {Subnet: IPv4Subnet{Address: [4]byte{2, 2, 2, 2}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddIPv6Batch([]IPv6Entry{{Subnet: v6Host}, {Subnet: v6Net}}); err != nil {
		t.Fatal(err)
	}

	// parseNetlinkAck edge cases: NLMSG_DONE, MinInt32 -> EPROTO, short NLMSG_ERROR, malformed length.
	doneMsg := make([]byte, 16)
	binary.NativeEndian.PutUint32(doneMsg[0:4], 16)
	binary.NativeEndian.PutUint16(doneMsg[4:6], unix.NLMSG_DONE)
	binary.NativeEndian.PutUint32(doneMsg[8:12], 9)
	binary.NativeEndian.PutUint32(doneMsg[12:16], 100)
	if done, err := parseNetlinkAck(doneMsg, 9, 100); !done || err != nil {
		t.Fatalf("NLMSG_DONE = (%v, %v)", done, err)
	}

	minIntMsg := make([]byte, 20)
	binary.NativeEndian.PutUint32(minIntMsg[0:4], 20)
	binary.NativeEndian.PutUint16(minIntMsg[4:6], unix.NLMSG_ERROR)
	binary.NativeEndian.PutUint32(minIntMsg[8:12], 9)
	binary.NativeEndian.PutUint32(minIntMsg[12:16], 100)
	minInt := int32(math.MinInt32)
	binary.NativeEndian.PutUint32(minIntMsg[16:20], uint32(minInt))
	if done, err := parseNetlinkAck(minIntMsg, 9, 100); !done || !errors.Is(err, syscall.EPROTO) {
		t.Fatalf("MinInt32 = (%v, %v), want EPROTO", done, err)
	}

	shortErr := make([]byte, 16)
	binary.NativeEndian.PutUint32(shortErr[0:4], 16)
	binary.NativeEndian.PutUint16(shortErr[4:6], unix.NLMSG_ERROR)
	binary.NativeEndian.PutUint32(shortErr[8:12], 9)
	binary.NativeEndian.PutUint32(shortErr[12:16], 100)
	if _, err := parseNetlinkAck(shortErr, 9, 100); err == nil {
		t.Fatal("short NLMSG_ERROR succeeded")
	}

	badLen := make([]byte, 16)
	binary.NativeEndian.PutUint32(badLen[0:4], 4)
	if _, err := parseNetlinkAck(badLen, 9, 100); err == nil {
		t.Fatal("malformed length succeeded")
	}

	// Closed ipsetNetlink returns EBADF; Close on nil is safe.
	var nilNL *ipsetNetlink
	nilNL.Close()
	closedNL := &ipsetNetlink{fd: -1}
	closedNL.Close()
	if err := closedNL.addSingle("s", 1, []byte{1, 2, 3, 4}, 0, 0); !errors.Is(err, unix.EBADF) {
		t.Fatalf("closed addSingle = %v", err)
	}
	if err := closedNL.addBatch("s", 1, nil); !errors.Is(err, unix.EBADF) {
		t.Fatalf("closed addBatch = %v", err)
	}
}
