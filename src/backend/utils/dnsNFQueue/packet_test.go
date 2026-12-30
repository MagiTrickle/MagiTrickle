package dnsNFQueue

import (
	"encoding/binary"
	"net"
	"net/netip"
	"testing"

	"github.com/miekg/dns"
)

var (
	server4 = netip.MustParseAddr("192.168.1.1")
	client4 = netip.MustParseAddr("192.168.1.33")
	server6 = netip.MustParseAddr("fd00::1")
	client6 = netip.MustParseAddr("fd00::33")
)

func response(t *testing.T, rrs ...string) []byte {
	t.Helper()
	msg := new(dns.Msg)
	msg.SetQuestion("example.com.", dns.TypeA)
	msg.Response = true
	for _, s := range rrs {
		rr, err := dns.NewRR(s)
		if err != nil {
			t.Fatal(err)
		}
		msg.Answer = append(msg.Answer, rr)
	}
	b, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// udpPacket строит пакет server:53 → client:40000; контрольная сумма — заглушка, если не zeroChecksum.
func udpPacket(src, dst netip.Addr, payload []byte, zeroChecksum bool) []byte {
	udp := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint16(udp[0:], 53)
	binary.BigEndian.PutUint16(udp[2:], 40000)
	binary.BigEndian.PutUint16(udp[4:], uint16(len(udp)))
	if !zeroChecksum {
		binary.BigEndian.PutUint16(udp[6:], 0x1234)
	}
	copy(udp[8:], payload)
	return ipPacketBytes(src, dst, protoUDP, udp)
}

func ipPacketBytes(src, dst netip.Addr, proto uint8, transport []byte) []byte {
	if src.Is4() {
		h := make([]byte, 20)
		h[0] = 0x45
		binary.BigEndian.PutUint16(h[2:], uint16(20+len(transport)))
		h[8] = 64
		h[9] = proto
		copy(h[12:], src.AsSlice())
		copy(h[16:], dst.AsSlice())
		return append(h, transport...)
	}
	h := make([]byte, 40)
	h[0] = 0x60
	binary.BigEndian.PutUint16(h[4:], uint16(len(transport)))
	h[6] = proto
	h[7] = 64
	copy(h[8:], src.AsSlice())
	copy(h[24:], dst.AsSlice())
	return append(h, transport...)
}

// checkUDP проверяет длины и контрольные суммы пересобранного пакета и возвращает его DNS-сообщение.
func checkUDP(t *testing.T, b []byte, wantUDPChecksum bool) *dns.Msg {
	t.Helper()
	p, ok := parseIP(b)
	if !ok {
		t.Fatal("rebuilt packet does not parse")
	}
	if !p.v6 {
		if got := int(binary.BigEndian.Uint16(b[2:4])); got != len(b) {
			t.Fatalf("IPv4 total length %d, packet is %d bytes", got, len(b))
		}
		if checksum(p.header, 0) != 0 {
			t.Fatal("bad IPv4 header checksum")
		}
	} else if got := int(binary.BigEndian.Uint16(b[4:6])); got != len(b)-40 {
		t.Fatalf("IPv6 payload length %d, want %d", got, len(b)-40)
	}
	udp := p.transport
	if got := int(binary.BigEndian.Uint16(udp[4:6])); got != len(udp) {
		t.Fatalf("UDP length %d, want %d", got, len(udp))
	}
	stored := binary.BigEndian.Uint16(udp[6:8])
	switch {
	case !wantUDPChecksum && stored != 0:
		t.Fatalf("UDP checksum %#x, want 0 (none)", stored)
	case wantUDPChecksum && checksum(udp, pseudoHeaderSum(p.src, p.dst, protoUDP, len(udp))) != 0:
		t.Fatal("bad UDP checksum")
	}
	var msg dns.Msg
	if err := msg.Unpack(udp[8:]); err != nil {
		t.Fatalf("rebuilt DNS message: %v", err)
	}
	return &msg
}

func dropAAAA(_ net.Addr, msg *dns.Msg, _ string, _ bool) *dns.Msg {
	out := msg.Copy()
	out.Answer = nil
	for _, rr := range msg.Answer {
		if rr.Header().Rrtype != dns.TypeAAAA {
			out.Answer = append(out.Answer, rr)
		}
	}
	return out
}

func TestProcessUDPRewritesResponse(t *testing.T) {
	payload := response(t, "example.com. 60 IN A 1.2.3.4", "example.com. 60 IN AAAA 2001:db8::1")
	for _, tc := range []struct {
		name         string
		src, dst     netip.Addr
		zeroChecksum bool
	}{
		{"ipv4", server4, client4, false},
		{"ipv4 without checksum", server4, client4, true},
		{"ipv6", server6, client6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotClient net.Addr
			hook := func(c net.Addr, m *dns.Msg, network string, canModify bool) *dns.Msg {
				gotClient = c
				if network != "udp" || !canModify {
					t.Errorf("network %q canModify %v", network, canModify)
				}
				return dropAAAA(c, m, network, canModify)
			}
			out := processPacket(udpPacket(tc.src, tc.dst, payload, tc.zeroChecksum), hook)
			if out == nil {
				t.Fatal("packet was not rewritten")
			}
			msg := checkUDP(t, out, !tc.zeroChecksum || tc.src.Is6())
			if len(msg.Answer) != 1 || msg.Answer[0].Header().Rrtype != dns.TypeA {
				t.Fatalf("answers %v", msg.Answer)
			}
			want := &net.UDPAddr{IP: tc.dst.AsSlice(), Port: 40000}
			if gotClient.String() != want.String() {
				t.Errorf("client %v, want %v", gotClient, want)
			}
		})
	}
}

func TestProcessUDPPassesUnchanged(t *testing.T) {
	called := 0
	keep := func(net.Addr, *dns.Msg, string, bool) *dns.Msg { called++; return nil }

	if out := processPacket(udpPacket(server4, client4, response(t, "example.com. 60 IN A 1.2.3.4"), false), keep); out != nil {
		t.Error("nil from hook must keep the packet")
	}
	if called != 1 {
		t.Fatalf("hook called %d times, want 1", called)
	}

	query := new(dns.Msg)
	query.SetQuestion("example.com.", dns.TypeA)
	qb, _ := query.Pack()
	fragment := udpPacket(server4, client4, response(t, "example.com. 60 IN A 1.2.3.4"), false)
	binary.BigEndian.PutUint16(fragment[6:], 0x2000) // MF
	for name, packet := range map[string][]byte{
		"query":    udpPacket(client4, server4, qb, false),
		"fragment": fragment,
		"garbage":  udpPacket(server4, client4, []byte{1, 2, 3}, false),
		"short":    {0x45, 0},
		"empty":    nil,
	} {
		if out := processPacket(packet, keep); out != nil {
			t.Errorf("%s: packet was rewritten", name)
		}
	}
	if called != 1 {
		t.Errorf("hook called for packets without a DNS response (%d calls)", called)
	}
}

func TestProcessUDPTruncatesLongerReply(t *testing.T) {
	payload := response(t, "example.com. 60 IN A 1.2.3.4")
	grow := func(_ net.Addr, m *dns.Msg, _ string, _ bool) *dns.Msg {
		out := m.Copy()
		for i := 0; i < 100; i++ {
			rr, _ := dns.NewRR("example.com. 60 IN A 10.0.0." + string(rune('0'+i%10)))
			out.Answer = append(out.Answer, rr)
		}
		return out
	}
	out := processPacket(udpPacket(server4, client4, payload, false), grow)
	if out == nil {
		t.Fatal("packet was not rewritten")
	}
	msg := checkUDP(t, out, true)
	p, _ := parseIP(out)
	if len(p.transport)-8 > dns.MinMsgSize || !msg.Truncated {
		t.Errorf("reply of %d bytes, truncated %v: want at most %d bytes with TC", len(p.transport)-8, msg.Truncated, dns.MinMsgSize)
	}
}

func TestProcessTCPObservesOnly(t *testing.T) {
	one := response(t, "example.com. 60 IN A 1.2.3.4")
	two := response(t, "example.com. 60 IN A 5.6.7.8")
	data := make([]byte, 0, 4+len(one)+len(two))
	for _, m := range [][]byte{one, two} {
		data = binary.BigEndian.AppendUint16(data, uint16(len(m)))
		data = append(data, m...)
	}
	tcp := make([]byte, 20, 20+len(data))
	binary.BigEndian.PutUint16(tcp[0:], 53)
	binary.BigEndian.PutUint16(tcp[2:], 40000)
	tcp[12] = 5 << 4
	tcp = append(tcp, data...)

	var got []string
	hook := func(c net.Addr, m *dns.Msg, network string, canModify bool) *dns.Msg {
		if network != "tcp" || canModify {
			t.Errorf("network %q canModify %v", network, canModify)
		}
		got = append(got, m.Answer[0].(*dns.A).A.String())
		return dropAAAA(c, m, network, canModify)
	}
	if out := processPacket(ipPacketBytes(server4, client4, protoTCP, tcp), hook); out != nil {
		t.Error("TCP segment was rewritten")
	}
	if len(got) != 2 || got[0] != "1.2.3.4" || got[1] != "5.6.7.8" {
		t.Errorf("responses seen: %v", got)
	}

	// A segment that continues a message from the previous one is skipped.
	called := false
	partial := append(tcp[:20:20], data[1:]...)
	processPacket(ipPacketBytes(server4, client4, protoTCP, partial), func(net.Addr, *dns.Msg, string, bool) *dns.Msg {
		called = true
		return nil
	})
	if called {
		t.Error("hook called for a segment without a message boundary")
	}

	// Valid 2-byte length framing containing malformed DNS payload stops cleanly.
	badDNS := append(tcp[:20:20], 0, 3, 0xff, 0xff, 0xff)
	processPacket(ipPacketBytes(server4, client4, protoTCP, badDNS), func(net.Addr, *dns.Msg, string, bool) *dns.Msg {
		called = true
		return nil
	})
	if called {
		t.Error("hook called for malformed TCP DNS payload")
	}

	// UDP hook returning an unpackable reply passes original packet through (returns nil).
	badLabel := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa."
	out := processPacket(udpPacket(server4, client4, one, false), func(net.Addr, *dns.Msg, string, bool) *dns.Msg {
		return &dns.Msg{Question: []dns.Question{{Name: badLabel, Qtype: dns.TypeA, Qclass: dns.ClassINET}}}
	})
	if out != nil {
		t.Error("expected nil when modified UDP DNS reply fails to pack")
	}
}
