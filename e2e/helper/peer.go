package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"
)

// Hosts behind the router. A host on the far end of a veth pair is modelled with raw frames, without network namespaces: the kernel would route anything sent through ordinary sockets to itself.

const (
	ethPAll  = 0x0003
	protoUDP = 17
)

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func openRaw(dev string) (fd int, iface *net.Interface, err error) {
	if iface, err = net.InterfaceByName(dev); err != nil {
		return 0, nil, err
	}
	if fd, err = syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(ethPAll))); err != nil {
		return 0, nil, err
	}
	return fd, iface, syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(ethPAll), Ifindex: iface.Index})
}

type udpPacket struct {
	srcMAC, dstMAC net.HardwareAddr
	src, dst       netip.AddrPort
	dscp           uint8
	payload        []byte
}

func checksum(parts ...[]byte) uint16 {
	var sum uint32
	for _, b := range parts { // every part but the last has an even length
		for i := 0; i < len(b); i += 2 {
			sum += uint32(b[i]) << 8
			if i+1 < len(b) {
				sum += uint32(b[i+1])
			}
		}
	}
	for sum > 0xffff {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

func (p udpPacket) frame() []byte {
	src, dst := p.src.Addr().AsSlice(), p.dst.Addr().AsSlice()
	udp := make([]byte, 8, 8+len(p.payload))
	binary.BigEndian.PutUint16(udp[0:], p.src.Port())
	binary.BigEndian.PutUint16(udp[2:], p.dst.Port())
	binary.BigEndian.PutUint16(udp[4:], uint16(8+len(p.payload)))
	udp = append(udp, p.payload...)
	csum := checksum(src, dst, []byte{0, protoUDP}, udp[4:6], udp)
	if csum == 0 {
		csum = 0xffff
	}
	binary.BigEndian.PutUint16(udp[6:], csum)

	var ip []byte
	etherType := uint16(0x0800)
	if p.src.Addr().Is4() {
		ip = make([]byte, 12, 20)
		ip[0], ip[1], ip[8], ip[9] = 0x45, (p.dscp&0x3f)<<2, 64, protoUDP
		binary.BigEndian.PutUint16(ip[2:], uint16(20+len(udp)))
		ip = append(append(ip, src...), dst...)
		binary.BigEndian.PutUint16(ip[10:], checksum(ip))
	} else {
		etherType = 0x86dd
		tc := (p.dscp & 0x3f) << 2
		ip = make([]byte, 8, 40)
		ip[0], ip[1], ip[6], ip[7] = 0x60|(tc>>4), tc<<4, protoUDP, 64
		binary.BigEndian.PutUint16(ip[4:], uint16(len(udp)))
		ip = append(append(ip, src...), dst...)
	}
	frame := append(append([]byte{}, p.dstMAC...), p.srcMAC...)
	frame = binary.BigEndian.AppendUint16(frame, etherType)
	return append(append(frame, ip...), udp...)
}

// receiveUDP returns the next UDP packet that arrived on the socket, skipping what was sent through it.
func receiveUDP(fd int) (udpPacket, error) {
	buf := make([]byte, 2048)
	for {
		n, from, err := syscall.Recvfrom(fd, buf, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return udpPacket{}, err
		}
		if ll, ok := from.(*syscall.SockaddrLinklayer); ok && ll.Pkttype == syscall.PACKET_OUTGOING || n < 14+28 {
			continue
		}
		b := append([]byte{}, buf[14:n]...)
		var src, dst netip.Addr
		var udp []byte
		switch {
		case b[0] == 0x45 && b[9] == protoUDP:
			src, dst, udp = netip.AddrFrom4([4]byte(b[12:16])), netip.AddrFrom4([4]byte(b[16:20])), b[20:]
		case b[0]>>4 == 6 && b[6] == protoUDP && len(b) >= 48:
			src, dst, udp = netip.AddrFrom16([16]byte(b[8:24])), netip.AddrFrom16([16]byte(b[24:40])), b[40:]
		default:
			continue
		}
		end := int(binary.BigEndian.Uint16(udp[4:]))
		if end < 8 || end > len(udp) {
			continue
		}
		return udpPacket{
			dstMAC:  append(net.HardwareAddr{}, buf[0:6]...),
			srcMAC:  append(net.HardwareAddr{}, buf[6:12]...),
			src:     netip.AddrPortFrom(src, binary.BigEndian.Uint16(udp[0:])),
			dst:     netip.AddrPortFrom(dst, binary.BigEndian.Uint16(udp[2:])),
			payload: udp[8:end],
		}, nil
	}
}

const askPayload = "ask"

func echo(dev string) error {
	fd, iface, err := openRaw(dev)
	if err != nil {
		return err
	}
	for {
		p, err := receiveUDP(fd)
		if err != nil {
			return err
		}
		if string(p.payload) != askPayload {
			continue
		}
		fmt.Printf("%s -> %s\n", p.src, p.dst)
		reply := udpPacket{srcMAC: p.dstMAC, dstMAC: p.srcMAC, src: p.dst, dst: p.src, payload: []byte(dev + "<-" + p.src.Addr().String())}
		if err := syscall.Sendto(fd, reply.frame(), 0, &syscall.SockaddrLinklayer{Ifindex: iface.Index}); err != nil {
			return err
		}
	}
}

func pickAskPort(port uint16) uint16 {
	if port != 0 {
		return port
	}
	var b [2]byte
	if _, err := rand.Read(b[:]); err == nil {
		return 20000 + binary.BigEndian.Uint16(b[:])%40000
	}
	return 20000
}

// ask sends count packets of one connection, each after the answer to the previous one, and prints every answer that
// differs from the one before it.
func ask(dev, routerDev, src, dst string, count int, dscp uint8, srcPort uint16) error {
	srcAddr, err := netip.ParseAddr(src)
	if err != nil {
		return err
	}
	dstAddr, err := netip.ParseAddr(dst)
	if err != nil {
		return err
	}
	mac, err := os.ReadFile("/sys/class/net/" + routerDev + "/address")
	if err != nil {
		return err
	}
	routerMAC, err := net.ParseMAC(strings.TrimSpace(string(mac)))
	if err != nil {
		return err
	}
	fd, iface, err := openRaw(dev)
	if err != nil {
		return err
	}
	if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 3}); err != nil {
		return err
	}

	// A new source port every time: an old conntrack entry must not answer for the current rules.
	port := pickAskPort(srcPort)
	p := udpPacket{
		srcMAC: iface.HardwareAddr, dstMAC: routerMAC,
		src: netip.AddrPortFrom(srcAddr, port), dst: netip.AddrPortFrom(dstAddr, 7777),
		dscp:    dscp,
		payload: []byte(askPayload),
	}
	last := ""
	for i := 0; i < count; i++ {
		if err := syscall.Sendto(fd, p.frame(), 0, &syscall.SockaddrLinklayer{Ifindex: iface.Index}); err != nil {
			return err
		}
		for {
			reply, err := receiveUDP(fd)
			if err != nil {
				return fmt.Errorf("no answer to packet %d: %w", i+1, err)
			}
			if reply.dst != p.src {
				continue
			}
			if answer := fmt.Sprintf("%s %s", reply.payload, reply.src.Addr()); answer != last {
				fmt.Println(answer)
				last = answer
			}
			break
		}
	}
	return nil
}
