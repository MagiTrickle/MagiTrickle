package netfilterTools

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"
	"syscall"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const (
	// 16 KiB fits a full 256-entry IPv6 batch echoed back in NLMSG_ERROR on
	// kernels without NETLINK_CAP_ACK (e.g. Keenetic Linux 3.4/3.10).
	ipsetRecvBufSize = 16384
	ipsetReqInitCap  = 512
)

var (
	kernelNetlinkAddr = &unix.SockaddrNetlink{Family: unix.AF_NETLINK}
	nlSendto          = unix.Sendto
	nlRecvfrom        = unix.Recvfrom
)

// ipsetNetlink sends IPSET_CMD_ADD messages over a persistent NETLINK_NETFILTER
// socket using reusable send/receive buffers, avoiding vishvananda/netlink's
// per-call 64 KiB heap allocation and getsockname syscall.
type ipsetNetlink struct {
	mu      sync.Mutex
	fd      int
	pid     uint32
	seq     uint32
	reqBuf  []byte
	recvBuf [ipsetRecvBufSize]byte
}

func newIPSetNetlink() (*ipsetNetlink, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	sa, err := unix.Getsockname(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	var pid uint32
	if nlsa, ok := sa.(*unix.SockaddrNetlink); ok {
		pid = nlsa.Pid
	}

	tv := nl.SocketTimeoutTv
	if tv.Sec == 0 && tv.Usec == 0 {
		tv.Sec = 30
	}
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv)
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	// Best-effort: avoids echoing large batch requests back in NLMSG_ERROR on Linux 4.2+.
	_ = unix.SetsockoptInt(fd, unix.SOL_NETLINK, unix.NETLINK_CAP_ACK, 1)

	return &ipsetNetlink{
		fd:     fd,
		pid:    pid,
		reqBuf: make([]byte, 0, ipsetReqInitCap),
	}, nil
}

func (s *ipsetNetlink) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fd >= 0 {
		_ = unix.Close(s.fd)
		s.fd = -1
	}
}

func (s *ipsetNetlink) addSingle(setName string, ipAttrType uint16, ip []byte, cidr uint8, timeout uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fd < 0 {
		return unix.EBADF
	}
	s.seq++
	s.reqBuf = encodeIpsetSingleAdd(s.reqBuf[:0], s.seq, setName, ipAttrType, ip, cidr, timeout)
	return s.sendAndAckLocked(s.reqBuf, s.seq)
}

func (s *ipsetNetlink) addBatch(setName string, ipAttrType uint16, entries []ipsetBatchEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fd < 0 {
		return unix.EBADF
	}
	s.seq++
	s.reqBuf = encodeIpsetBatchAdd(s.reqBuf[:0], s.seq, setName, ipAttrType, entries)
	return s.sendAndAckLocked(s.reqBuf, s.seq)
}

func (s *ipsetNetlink) sendAndAckLocked(msg []byte, seq uint32) error {
	for {
		err := nlSendto(s.fd, msg, 0, kernelNetlinkAddr)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		break
	}

	for {
		n, from, err := nlRecvfrom(s.fd, s.recvBuf[:], 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("empty netlink response")
		}
		if sa, ok := from.(*unix.SockaddrNetlink); !ok || sa.Pid != 0 {
			return fmt.Errorf("unexpected netlink sender: %v", from)
		}
		done, err := parseNetlinkAck(s.recvBuf[:n], seq, s.pid)
		if err != nil || done {
			return err
		}
	}
}

func parseNetlinkAck(buf []byte, seq, pid uint32) (bool, error) {
	for len(buf) >= unix.SizeofNlMsghdr {
		msgLen := binary.NativeEndian.Uint32(buf[0:4])
		msgType := binary.NativeEndian.Uint16(buf[4:6])
		msgSeq := binary.NativeEndian.Uint32(buf[8:12])
		msgPid := binary.NativeEndian.Uint32(buf[12:16])

		if msgSeq == seq && (pid == 0 || msgPid == pid) {
			switch msgType {
			case unix.NLMSG_ERROR:
				// Decode errno even if a huge echoed request tail was truncated.
				if msgLen < unix.SizeofNlMsghdr+4 || len(buf) < unix.SizeofNlMsghdr+4 {
					return false, errors.New("short netlink error message")
				}
				errno := int32(binary.NativeEndian.Uint32(buf[16:20]))
				if errno == 0 {
					return true, nil
				}
				if errno == math.MinInt32 {
					return true, syscall.EPROTO
				}
				if errno < 0 {
					errno = -errno
				}
				if int(errno) >= nl.IPSET_ERR_PRIVATE {
					return true, nl.IPSetError(uintptr(errno))
				}
				return true, syscall.Errno(errno)
			case unix.NLMSG_DONE:
				return true, nil
			}
		}

		if msgLen < unix.SizeofNlMsghdr || int(msgLen) > len(buf) {
			return false, fmt.Errorf("malformed netlink message length %d (buf %d)", msgLen, len(buf))
		}
		next := nlaAlign(int(msgLen))
		if next > len(buf) {
			break
		}
		buf = buf[next:]
	}
	return false, nil
}

func nlaAlign(n int) int {
	return (n + 3) &^ 3
}

func appendIpsetHeader(buf []byte, seq uint32, setName string) []byte {
	// nlmsghdr (16 bytes) + nfgenmsg (4 bytes)
	start := len(buf)
	var hdr [unix.SizeofNlMsghdr + 4]byte
	buf = append(buf, hdr[:]...)
	binary.NativeEndian.PutUint16(buf[start+4:start+6], uint16(nl.IPSET_CMD_ADD|(unix.NFNL_SUBSYS_IPSET<<8)))
	binary.NativeEndian.PutUint16(buf[start+6:start+8], uint16(unix.NLM_F_REQUEST|unix.NLM_F_ACK))
	binary.NativeEndian.PutUint32(buf[start+8:start+12], seq)
	buf[start+16] = uint8(unix.AF_NETLINK)
	buf[start+17] = nl.NFNETLINK_V0

	buf = appendAttrU8(buf, nl.IPSET_ATTR_PROTOCOL, nl.IPSET_PROTOCOL)
	buf = appendAttrStringZ(buf, nl.IPSET_ATTR_SETNAME, setName)
	return buf
}

func appendAttrHeader(buf []byte, length, attrType uint16) []byte {
	start := len(buf)
	buf = append(buf, 0, 0, 0, 0)
	binary.NativeEndian.PutUint16(buf[start:start+2], length)
	binary.NativeEndian.PutUint16(buf[start+2:start+4], attrType)
	return buf
}

func appendAttrU8(buf []byte, attrType uint16, v uint8) []byte {
	buf = appendAttrHeader(buf, 5, attrType)
	return append(buf, v, 0, 0, 0)
}

func appendAttrU32BE(buf []byte, attrType uint16, v uint32) []byte {
	buf = appendAttrHeader(buf, 8, attrType)
	return binary.BigEndian.AppendUint32(buf, v)
}

func appendAttrStringZ(buf []byte, attrType uint16, s string) []byte {
	rawLen := 4 + len(s) + 1
	buf = appendAttrHeader(buf, uint16(rawLen), attrType)
	buf = append(buf, s...)
	buf = append(buf, 0)
	for pad := nlaAlign(rawLen) - rawLen; pad > 0; pad-- {
		buf = append(buf, 0)
	}
	return buf
}

func appendIpsetEntryData(buf []byte, ipAttrType uint16, ip []byte, cidr uint8, timeout, lineNo uint32) []byte {
	dataStart := len(buf)
	buf = appendAttrHeader(buf, 0, nl.IPSET_ATTR_DATA|nl.NLA_F_NESTED)

	buf = appendAttrU32BE(buf, nl.IPSET_ATTR_TIMEOUT|nl.NLA_F_NET_BYTEORDER, timeout)

	// IPSET_ATTR_IP (nested) -> IPSET_ATTR_IPADDR_IPV4/6 (4 or 16 bytes, already 4-byte aligned)
	ipLen := uint16(4 + len(ip))
	buf = appendAttrHeader(buf, 4+ipLen, nl.IPSET_ATTR_IP|nl.NLA_F_NESTED)
	buf = appendAttrHeader(buf, ipLen, ipAttrType|nl.NLA_F_NET_BYTEORDER)
	buf = append(buf, ip...)

	if cidr != 0 {
		buf = appendAttrU8(buf, nl.IPSET_ATTR_CIDR, cidr)
	}
	buf = appendAttrU32BE(buf, nl.IPSET_ATTR_LINENO|nl.NLA_F_NET_BYTEORDER, lineNo)

	binary.NativeEndian.PutUint16(buf[dataStart:dataStart+2], uint16(len(buf)-dataStart))
	return buf
}

func encodeIpsetSingleAdd(buf []byte, seq uint32, setName string, ipAttrType uint16, ip []byte, cidr uint8, timeout uint32) []byte {
	start := len(buf)
	buf = appendIpsetHeader(buf, seq, setName)
	buf = appendIpsetEntryData(buf, ipAttrType, ip, cidr, timeout, 0)
	binary.NativeEndian.PutUint32(buf[start:start+4], uint32(len(buf)-start))
	return buf
}

func encodeIpsetBatchAdd(buf []byte, seq uint32, setName string, ipAttrType uint16, entries []ipsetBatchEntry) []byte {
	start := len(buf)
	buf = appendIpsetHeader(buf, seq, setName)
	buf = appendAttrU32BE(buf, nl.IPSET_ATTR_LINENO|nl.NLA_F_NET_BYTEORDER, 1)

	adtStart := len(buf)
	buf = appendAttrHeader(buf, 0, nl.IPSET_ATTR_ADT|nl.NLA_F_NESTED)
	for i, e := range entries {
		buf = appendIpsetEntryData(buf, ipAttrType, e.ip, e.cidr, e.timeout, uint32(i+1))
	}
	binary.NativeEndian.PutUint16(buf[adtStart:adtStart+2], uint16(len(buf)-adtStart))
	binary.NativeEndian.PutUint32(buf[start:start+4], uint32(len(buf)-start))
	return buf
}
