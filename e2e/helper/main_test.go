package main

import (
	"encoding/binary"
	"net"
	"net/netip"
	"testing"

	"github.com/miekg/dns"
)

func TestAnswerHTTPSRecord(t *testing.T) {
	zone := []Record{
		{Name: "https.fake.test", Type: "HTTPS", Value: "1 . alpn=h2 ipv4hint=203.0.113.200 ipv6hint=2001:db8:200::1"},
	}
	m := new(dns.Msg)
	answer(zone, "https.fake.test", dns.TypeHTTPS, m)
	if len(m.Answer) != 1 {
		t.Fatalf("answers = %v, want 1 HTTPS RR", m.Answer)
	}
	h, ok := m.Answer[0].(*dns.HTTPS)
	if !ok {
		t.Fatalf("answer type = %T, want *dns.HTTPS", m.Answer[0])
	}
	var hasALPN, hasV4, hasV6 bool
	for _, kv := range h.Value {
		switch kv.(type) {
		case *dns.SVCBAlpn:
			hasALPN = true
		case *dns.SVCBIPv4Hint:
			hasV4 = true
		case *dns.SVCBIPv6Hint:
			hasV6 = true
		}
	}
	if !hasALPN || !hasV4 || !hasV6 {
		t.Errorf("parsed HTTPS params incomplete: alpn=%v v4=%v v6=%v (%v)", hasALPN, hasV4, hasV6, h)
	}
}

func TestUDPFrameZeroChecksumNormalizedToFFFF(t *testing.T) {
	p := udpPacket{
		srcMAC:  net.HardwareAddr{0, 1, 2, 3, 4, 5},
		dstMAC:  net.HardwareAddr{6, 7, 8, 9, 10, 11},
		src:     netip.MustParseAddrPort("[2001:db8:1::2]:20000"),
		dst:     netip.MustParseAddrPort("[2001:db8:200::1]:7777"),
		payload: make([]byte, 2),
	}
	// Pick a 2-byte payload that forces the raw one's-complement checksum to 0x0000.
	raw := p.frame()
	cur := binary.BigEndian.Uint16(raw[14+40+6 : 14+40+8])
	binary.BigEndian.PutUint16(p.payload, cur)

	frame := p.frame()
	got := binary.BigEndian.Uint16(frame[14+40+6 : 14+40+8])
	if got != 0xffff {
		t.Fatalf("IPv6 UDP checksum = 0x%04x, want 0xffff", got)
	}
}
