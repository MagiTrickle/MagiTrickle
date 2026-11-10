package dnsNFQueue

import (
	"encoding/binary"
	"net"
	"net/netip"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

const (
	protoTCP = 6
	protoUDP = 17
)

// ipPacket — разобранный IP-пакет. Срезы указывают в исходный буфер.
type ipPacket struct {
	header    []byte // IP-заголовок целиком
	v6        bool
	proto     uint8
	src, dst  netip.Addr
	transport []byte // заголовок транспорта и данные, без хвоста за длиной из IP
}

// parseIP разбирает IPv4/IPv6-пакет; фрагменты и IPv6 с заголовками расширения пропускаются.
func parseIP(b []byte) (ipPacket, bool) {
	if len(b) == 0 {
		return ipPacket{}, false
	}
	switch b[0] >> 4 {
	case 4:
		if len(b) < 20 {
			return ipPacket{}, false
		}
		headerLen := int(b[0]&0x0f) * 4
		total := int(binary.BigEndian.Uint16(b[2:4]))
		if headerLen < 20 || total < headerLen || total > len(b) {
			return ipPacket{}, false
		}
		// Флаг MF или ненулевое смещение — фрагмент.
		if binary.BigEndian.Uint16(b[6:8])&0x3fff != 0 {
			return ipPacket{}, false
		}
		return ipPacket{
			header:    b[:headerLen],
			proto:     b[9],
			src:       netip.AddrFrom4([4]byte(b[12:16])),
			dst:       netip.AddrFrom4([4]byte(b[16:20])),
			transport: b[headerLen:total],
		}, true
	case 6:
		if len(b) < 40 {
			return ipPacket{}, false
		}
		payloadLen := int(binary.BigEndian.Uint16(b[4:6]))
		if 40+payloadLen > len(b) {
			return ipPacket{}, false
		}
		return ipPacket{
			header:    b[:40],
			v6:        true,
			proto:     b[6],
			src:       netip.AddrFrom16([16]byte(b[8:24])),
			dst:       netip.AddrFrom16([16]byte(b[24:40])),
			transport: b[40 : 40+payloadLen],
		}, true
	}
	return ipPacket{}, false
}

// processPacket передаёт ответ из пакета в hook и возвращает пакет-замену или nil.
func processPacket(b []byte, hook Hook) []byte {
	p, ok := parseIP(b)
	if !ok {
		return nil
	}
	switch p.proto {
	case protoUDP:
		return processUDP(p, hook)
	case protoTCP:
		processTCP(p, hook)
	}
	return nil
}

func processUDP(p ipPacket, hook Hook) []byte {
	t := p.transport
	if len(t) < 8 {
		return nil
	}
	udpLen := int(binary.BigEndian.Uint16(t[4:6]))
	if udpLen < 8 || udpLen > len(t) {
		return nil
	}
	payload := t[8:udpLen]

	var msg dns.Msg
	if msg.Unpack(payload) != nil || !msg.Response {
		return nil
	}
	client := &net.UDPAddr{IP: p.dst.AsSlice(), Port: int(binary.BigEndian.Uint16(t[2:4]))}
	reply := hook(client, &msg, "udp", true)
	if reply == nil {
		return nil
	}

	packed, err := packReply(reply, len(payload))
	if err != nil {
		log.Error().Err(err).Str("clientAddr", client.String()).Msg("failed to pack modified DNS response, passing the original")
		return nil
	}
	return buildUDP(p, t[:8], packed)
}

// packReply упаковывает ответ; если он длиннее исходного, обрезает его с флагом TC.
func packReply(reply *dns.Msg, originalLen int) ([]byte, error) {
	reply.Compress = true
	packed, err := reply.Pack()
	if err != nil || len(packed) <= originalLen {
		return packed, err
	}
	reply.Truncate(max(originalLen, dns.MinMsgSize))
	return reply.Pack()
}

// processTCP передаёт ответы из TCP-сегмента; менять их нельзя (собьются номера последовательности).
func processTCP(p ipPacket, hook Hook) {
	t := p.transport
	if len(t) < 20 {
		return
	}
	dataOffset := int(t[12]>>4) * 4
	if dataOffset < 20 || dataOffset > len(t) {
		return
	}
	data := t[dataOffset:]
	client := &net.TCPAddr{IP: p.dst.AsSlice(), Port: int(binary.BigEndian.Uint16(t[2:4]))}
	for len(data) >= 2 {
		n := int(binary.BigEndian.Uint16(data[:2]))
		if n == 0 || 2+n > len(data) {
			return
		}
		var msg dns.Msg
		if msg.Unpack(data[2:2+n]) != nil {
			return
		}
		if msg.Response {
			hook(client, &msg, "tcp", false)
		}
		data = data[2+n:]
	}
}

// buildUDP собирает пакет с новыми данными, пересчитывая длины и контрольные суммы.
func buildUDP(p ipPacket, udpHeader, payload []byte) []byte {
	headerLen := len(p.header)
	udpLen := 8 + len(payload)
	out := make([]byte, headerLen+udpLen)
	copy(out, p.header)
	copy(out[headerLen:], udpHeader[:8])
	copy(out[headerLen+8:], payload)

	binary.BigEndian.PutUint16(out[headerLen+4:], uint16(udpLen))
	if p.v6 {
		binary.BigEndian.PutUint16(out[4:], uint16(udpLen))
	} else {
		binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
		out[10], out[11] = 0, 0
		binary.BigEndian.PutUint16(out[10:], checksum(out[:headerLen], 0))
	}

	hadChecksum := udpHeader[6] != 0 || udpHeader[7] != 0
	out[headerLen+6], out[headerLen+7] = 0, 0
	if p.v6 || hadChecksum {
		sum := checksum(out[headerLen:], pseudoHeaderSum(p.src, p.dst, protoUDP, udpLen))
		if sum == 0 {
			sum = 0xffff // ноль в UDP означает «без контрольной суммы»
		}
		binary.BigEndian.PutUint16(out[headerLen+6:], sum)
	}
	return out
}

// checksum — контрольная сумма Интернета (RFC 1071) по b с начальной суммой initial.
func checksum(b []byte, initial uint32) uint16 {
	sum := initial
	for len(b) >= 2 {
		sum += uint32(b[0])<<8 | uint32(b[1])
		b = b[2:]
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum > 0xffff {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// pseudoHeaderSum — сумма псевдозаголовка TCP/UDP для IPv4 и IPv6.
func pseudoHeaderSum(src, dst netip.Addr, proto uint8, length int) uint32 {
	var sum uint32
	for _, addr := range [][]byte{src.AsSlice(), dst.AsSlice()} {
		for i := 0; i < len(addr); i += 2 {
			sum += uint32(addr[i])<<8 | uint32(addr[i+1])
		}
	}
	return sum + uint32(proto) + uint32(length)
}
