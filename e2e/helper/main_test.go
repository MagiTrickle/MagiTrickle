package main

import (
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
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

func TestUDPFrameSetsDSCP(t *testing.T) {
	v4 := (udpPacket{
		srcMAC:  net.HardwareAddr{0, 1, 2, 3, 4, 5},
		dstMAC:  net.HardwareAddr{6, 7, 8, 9, 10, 11},
		src:     netip.MustParseAddrPort("198.18.1.2:20000"),
		dst:     netip.MustParseAddrPort("203.0.113.200:7777"),
		dscp:    26,
		payload: []byte(askPayload),
	}).frame()
	if got := v4[14+1]; got != 26<<2 {
		t.Fatalf("IPv4 DSCP/TOS byte = 0x%02x, want 0x%02x", got, 26<<2)
	}
	if sum := checksum(v4[14 : 14+20]); sum != 0 {
		t.Fatalf("IPv4 header checksum invalid: residual 0x%04x", sum)
	}

	v6 := (udpPacket{
		srcMAC:  net.HardwareAddr{0, 1, 2, 3, 4, 5},
		dstMAC:  net.HardwareAddr{6, 7, 8, 9, 10, 11},
		src:     netip.MustParseAddrPort("[2001:db8:1::2]:20000"),
		dst:     netip.MustParseAddrPort("[2001:db8:200::1]:7777"),
		dscp:    46,
		payload: []byte(askPayload),
	}).frame()
	tc := ((v6[14] & 0x0f) << 4) | (v6[14+1] >> 4)
	if v6[14]>>4 != 6 || tc != 46<<2 {
		t.Fatalf("IPv6 version=%d tc=0x%02x, want version=6 tc=0x%02x", v6[14]>>4, tc, 46<<2)
	}
}

func TestGenerateSelfSignedCert(t *testing.T) {
	tlsCert, certPEM, err := generateSelfSignedCert()
	if err != nil || len(tlsCert.Certificate) == 0 {
		t.Fatalf("generateSelfSignedCert: %v", err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("certPEM is not valid PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{DNSName: "127.0.0.1", Roots: pool}); err != nil {
		t.Fatalf("cert failed verification for 127.0.0.1: %v", err)
	}
}

func TestPickAskPort(t *testing.T) {
	if got := pickAskPort(34567); got != 34567 {
		t.Fatalf("pickAskPort(34567) = %d, want 34567", got)
	}
	seen := make(map[uint16]struct{}, 16)
	for range 16 {
		p := pickAskPort(0)
		if p < 20000 || p >= 60000 {
			t.Fatalf("pickAskPort(0) = %d, want [20000, 60000)", p)
		}
		seen[p] = struct{}{}
	}
	if len(seen) < 2 {
		t.Fatalf("pickAskPort(0) returned only %d distinct port(s)", len(seen))
	}
}
