package dnsNFQueue

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"testing"

	nfqueue "github.com/florianl/go-nfqueue/v2"
	"github.com/mdlayher/netlink"
	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

type tempTimeoutErr struct{}

func (tempTimeoutErr) Error() string   { return "timeout" }
func (tempTimeoutErr) Timeout() bool   { return true }
func (tempTimeoutErr) Temporary() bool { return true }

func TestInterceptorErrorsAndPanicRecovery(t *testing.T) {
	// Panic inside hook is recovered and packet passes unchanged (modified == nil).
	verdictCh := make(chan []byte, 1)
	ic := testInterceptor(2, func(net.Addr, *dns.Msg, string, bool) *dns.Msg {
		panic("hook boom")
	}, func(_ uint32, mod []byte) error {
		verdictCh <- mod
		return errors.New("verdict write failed")
	})
	defer ic.Close()

	// PacketID == nil is ignored.
	if ret := ic.handle(nfqueue.Attribute{}); ret != 0 {
		t.Fatalf("nil PacketID ret = %d, want 0", ret)
	}

	pkt := udpPacket(server4, client4, response(t, "example.com. 60 IN A 203.0.113.1"), false)
	if ret := ic.handle(nfAttr(7, pkt)); ret != 0 {
		t.Fatalf("handle ret = %d", ret)
	}
	if mod := <-verdictCh; mod != nil {
		t.Fatalf("panicked hook produced modified packet of %d bytes, want nil", len(mod))
	}

	// onError branches:
	errFn := ic.onError(ic.ctx)
	// 1. Timeout/Temporary OpError -> 0 (keep going)
	if ret := errFn(&netlink.OpError{Op: "receive", Err: tempTimeoutErr{}}); ret != 0 {
		t.Fatalf("timeout OpError ret = %d, want 0", ret)
	}
	// 2. ENOBUFS -> 0 (warn and keep going)
	if ret := errFn(unix.ENOBUFS); ret != 0 {
		t.Fatalf("ENOBUFS ret = %d, want 0", ret)
	}
	// 3. Fatal error -> 1 and published on Err()
	if ret := errFn(errors.New("socket closed")); ret != 1 {
		t.Fatalf("fatal error ret = %d, want 1", ret)
	}
	select {
	case err := <-ic.Err():
		if err == nil {
			t.Fatal("Err() received nil")
		}
	default:
		t.Fatal("fatal error not sent to Err()")
	}
	// 4. Cancelled ctx -> 1 immediately
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ret := ic.onError(ctx)(errors.New("after cancel")); ret != 1 {
		t.Fatalf("cancelled ctx ret = %d, want 1", ret)
	}
}

func TestPacketMalformedAndBoundaryCases(t *testing.T) {
	called := 0
	hook := func(net.Addr, *dns.Msg, string, bool) *dns.Msg { called++; return nil }

	// IPv4 with invalid IHL (< 20 bytes), total < headerLen, total > len(b), unknown IP version
	badIPv4IHL := make([]byte, 20)
	badIPv4IHL[0] = 0x44 // IHL=4 (16 bytes)
	badIPv4Total := make([]byte, 20)
	badIPv4Total[0] = 0x45
	binary.BigEndian.PutUint16(badIPv4Total[2:], 100)

	// IPv6 truncated header and payloadLen > len(b)
	badIPv6Short := make([]byte, 30)
	badIPv6Short[0] = 0x60
	badIPv6Len := make([]byte, 40)
	badIPv6Len[0] = 0x60
	binary.BigEndian.PutUint16(badIPv6Len[4:], 100)

	// Unknown IP version (3)
	badVer := []byte{0x35, 0, 0, 20}

	// Non-UDP/TCP protocol (ICMP = 1)
	icmp := ipPacketBytes(server4, client4, 1, []byte{8, 0, 0, 0, 0, 0, 0, 0})

	// UDP truncated header (<8) and invalid udpLen
	shortUDP := ipPacketBytes(server4, client4, protoUDP, []byte{0, 53, 0, 1})
	badUDPLen := ipPacketBytes(server4, client4, protoUDP, []byte{0, 53, 0, 1, 0, 200, 0, 0})

	// TCP truncated header (<20), invalid dataOffset (<20), and zero-length DNS framing
	shortTCP := ipPacketBytes(server4, client4, protoTCP, make([]byte, 10))
	badTCPOff := make([]byte, 20)
	badTCPOff[12] = 3 << 4 // 12 bytes < 20
	badTCPOffPkt := ipPacketBytes(server4, client4, protoTCP, badTCPOff)
	zeroLenTCP := make([]byte, 22)
	zeroLenTCP[12] = 5 << 4
	zeroLenTCPPkt := ipPacketBytes(server4, client4, protoTCP, zeroLenTCP)

	for name, pkt := range map[string][]byte{
		"badIPv4IHL":   badIPv4IHL,
		"badIPv4Total": badIPv4Total,
		"badIPv6Short": badIPv6Short,
		"badIPv6Len":   badIPv6Len,
		"badVer":       badVer,
		"icmp":         icmp,
		"shortUDP":     shortUDP,
		"badUDPLen":    badUDPLen,
		"shortTCP":     shortTCP,
		"badTCPOff":    badTCPOffPkt,
		"zeroLenTCP":   zeroLenTCPPkt,
	} {
		if out := processPacket(pkt, hook); out != nil {
			t.Errorf("%s: got rewritten packet, want nil", name)
		}
	}
	if called != 0 {
		t.Errorf("hook called %d times on malformed packets, want 0", called)
	}

	// Odd-length slice checksum (tests len(b)==1 tail in checksum).
	if sum := checksum([]byte{0x12, 0x34, 0x56}, 0); sum == 0 {
		t.Error("unexpected zero checksum")
	}

	// buildUDP when calculated UDP checksum equals 0 must store 0xffff per RFC 768.
	p := ipPacket{
		header: make([]byte, 20),
		proto:  protoUDP,
		src:    server4,
		dst:    client4,
	}
	p.header[0] = 0x45
	p.header[9] = protoUDP
	copy(p.header[12:], server4.AsSlice())
	copy(p.header[16:], client4.AsSlice())
	udpHdr := []byte{0, 53, 0x9c, 0x40, 0, 10, 0x00, 0x01} // non-zero checksum -> hadChecksum=true
	// Pick 2-byte payload so checksum over pseudo+udp evaluates to 0.
	base := buildUDP(p, udpHdr, []byte{0, 0})
	// Compute payload word equal to current checksum complement so new checksum becomes 0 -> 0xffff.
	curSum := binary.BigEndian.Uint16(base[26:28])
	zeroPayload := []byte{byte(curSum >> 8), byte(curSum)}
	out := buildUDP(p, udpHdr, zeroPayload)
	if got := binary.BigEndian.Uint16(out[26:28]); got != 0xffff {
		t.Fatalf("RFC 768 zero UDP checksum = %#x, want 0xffff", got)
	}
}
