package dnsNFQueue

import (
	"net"
	"testing"

	"github.com/miekg/dns"
)

func FuzzProcessPacket(f *testing.F) {
	// Seed with valid IPv4/IPv6 UDP & TCP DNS packets plus malformed inputs.
	msg := new(dns.Msg)
	msg.SetQuestion("fuzz.example.", dns.TypeA)
	msg.Response = true
	msg.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: "fuzz.example.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.IPv4(203, 0, 113, 1),
	}}
	wire, _ := msg.Pack()
	f.Add(udpPacket(server4, client4, wire, false))
	f.Add(udpPacket(server6, client6, wire, false))
	tcpHdr := make([]byte, 20+2+len(wire))
	tcpHdr[12] = 5 << 4 // data offset = 20 bytes
	tcpHdr[20] = byte(len(wire) >> 8)
	tcpHdr[21] = byte(len(wire))
	copy(tcpHdr[22:], wire)
	f.Add(ipPacketBytes(server4, client4, protoTCP, tcpHdr))
	f.Add([]byte{})
	f.Add([]byte{0x45, 0x00, 0x00, 0x14})
	f.Add([]byte{0x60, 0x00, 0x00, 0x00, 0x00, 0x08, 17, 64})

	f.Fuzz(func(t *testing.T, pkt []byte) {
		if len(pkt) > 65535 {
			return
		}
		// Observe-only hook must never panic.
		_ = processPacket(pkt, func(_ net.Addr, _ *dns.Msg, _ string, _ bool) *dns.Msg {
			return nil
		})
		// Rewrite hook returning stripped answer must produce a valid parseable IP packet if non-nil.
		if rewritten := processPacket(pkt, func(_ net.Addr, m *dns.Msg, _ string, canModify bool) *dns.Msg {
			if !canModify {
				return nil
			}
			cp := m.Copy()
			cp.Answer = nil
			return cp
		}); rewritten != nil {
			if _, ok := parseIP(rewritten); !ok {
				t.Fatalf("rewritten packet failed parseIP (len=%d)", len(rewritten))
			}
		}
	})
}
