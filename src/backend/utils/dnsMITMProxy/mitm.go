package dnsMITMProxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	maxTCPMsgSize = 65535

	// tcpConnsPerSlot is how many client TCP connections may be open per concurrent request slot. A connection waits
	// for its next query without holding a slot, but the number of connections still needs a ceiling.
	tcpConnsPerSlot = 2
)

type DNSMITMProxy struct {
	RequestHook  func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, error)
	ResponseHook func(net.Addr, dns.Msg, dns.Msg, string) (*dns.Msg, error)

	// Private fields
	bufferPool  *sync.Pool
	tcpConnPool *connPool
	udpConnPool *connPool
	semaphore   chan struct{} // limits requests being processed (UDP and TCP)
	tcpConns    chan struct{} // limits open client TCP connections
	timeout     time.Duration
}

func NewDNSMITMProxy(addr string, maxIdleConns, maxConcurrent uint, timeout time.Duration) *DNSMITMProxy {
	return &DNSMITMProxy{
		bufferPool: &sync.Pool{
			New: func() interface{} {
				buf := make([]byte, dns.MaxMsgSize)
				return &buf
			},
		},
		timeout:     timeout,
		tcpConnPool: newConnPool("tcp", addr, maxIdleConns),
		udpConnPool: newConnPool("udp", addr, maxIdleConns),
		semaphore:   make(chan struct{}, maxConcurrent),
		tcpConns:    make(chan struct{}, maxConcurrent*tcpConnsPerSlot),
	}
}

// Close closes all connection pools and releases resources
func (p *DNSMITMProxy) Close() error {
	if p.tcpConnPool != nil {
		p.tcpConnPool.Close()
	}
	if p.udpConnPool != nil {
		p.udpConnPool.Close()
	}
	return nil
}

func (p *DNSMITMProxy) requestUpstreamDNS(ctx context.Context, req []byte, network string) ([]byte, error) {
	var pool *connPool
	if network == "tcp" {
		pool = p.tcpConnPool
	} else {
		pool = p.udpConnPool
	}

	upstreamConn, err := pool.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to dial DNS upstream: %w", err)
	}

	// Set deadline based on context or default timeout
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(p.timeout)
	}
	err = upstreamConn.SetDeadline(deadline)
	if err != nil {
		_ = upstreamConn.Close()
		return nil, fmt.Errorf("failed to set deadline: %w", err)
	}

	if network == "tcp" {
		lenBuf := []byte{byte(len(req) >> 8), byte(len(req))}
		_, err = upstreamConn.Write(lenBuf)
		if err != nil {
			_ = upstreamConn.Close()
			return nil, fmt.Errorf("failed to write length: %w", err)
		}
	}

	_, err = upstreamConn.Write(req)
	if err != nil {
		_ = upstreamConn.Close()
		return nil, fmt.Errorf("failed to write request: %w", err)
	}

	var resp []byte
	if network == "tcp" {
		// Read length prefix directly with bytes
		lenBuf := make([]byte, 2)
		_, err = io.ReadFull(upstreamConn, lenBuf)
		if err != nil {
			_ = upstreamConn.Close()
			return nil, fmt.Errorf("failed to read length: %w", err)
		}
		respLen := int(lenBuf[0])<<8 | int(lenBuf[1])
		if respLen > maxTCPMsgSize {
			_ = upstreamConn.Close()
			return nil, fmt.Errorf("response too large: %d", respLen)
		}

		resp = make([]byte, respLen)
		_, err = io.ReadFull(upstreamConn, resp)
		if err != nil {
			_ = upstreamConn.Close()
			return nil, fmt.Errorf("failed to read response: %w", err)
		}
	} else {
		bufPtr := p.bufferPool.Get().(*[]byte)
		defer p.bufferPool.Put(bufPtr)
		buf := *bufPtr

		n, err := upstreamConn.Read(buf)
		if err != nil {
			_ = upstreamConn.Close()
			return nil, fmt.Errorf("failed to read response: %w", err)
		}
		resp = make([]byte, n)
		copy(resp, buf[:n])
	}

	// Return connection to pool
	pool.Put(upstreamConn)

	return resp, nil
}

func (p *DNSMITMProxy) processReq(ctx context.Context, clientAddr net.Addr, req []byte, network string) ([]byte, error) {
	// Check context before processing
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var reqMsg dns.Msg
	if p.RequestHook != nil || p.ResponseHook != nil {
		err := reqMsg.Unpack(req)
		if err != nil {
			return nil, fmt.Errorf("failed to parse request: %w", err)
		}
	}

	if p.RequestHook != nil {
		modifiedReq, modifiedResp, err := p.RequestHook(clientAddr, reqMsg, network)
		if err != nil {
			return nil, fmt.Errorf("request hook error: %w", err)
		}
		if modifiedResp != nil {
			resp, err := modifiedResp.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to send modified response: %w", err)
			}
			return resp, nil
		}
		if modifiedReq != nil {
			reqMsg = *modifiedReq
			req, err = reqMsg.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to pack modified request: %w", err)
			}
		}
	}

	// Check context before making upstream request
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	resp, err := p.requestUpstreamDNS(ctx, req, network)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}

	if p.ResponseHook != nil {
		var respMsg dns.Msg
		err = respMsg.Unpack(resp)
		respMsg.Compress = true
		if err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}

		modifiedResp, err := p.ResponseHook(clientAddr, reqMsg, respMsg, network)
		if err != nil {
			return nil, fmt.Errorf("response hook error: %w", err)
		}
		if modifiedResp != nil {
			resp, err = modifiedResp.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to send modified response: %w", err)
			}
			return resp, nil
		}
	}

	return resp, nil
}

// processReqLimited waits for a free request slot and processes the request. A TCP connection holds a slot only while
// its query is processed, not while it waits for the client to send the next one.
func (p *DNSMITMProxy) processReqLimited(ctx context.Context, clientAddr net.Addr, req []byte, network string) ([]byte, error) {
	select {
	case p.semaphore <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-p.semaphore }()
	return p.processReq(ctx, clientAddr, req, network)
}

func (p *DNSMITMProxy) handleTCPConnection(ctx context.Context, clientConn net.Conn) {
	defer func() { _ = clientConn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = clientConn.Close() })
	defer stop()

	// RFC 7766: a client may send several queries over one connection; keep serving until it hangs up,
	// goes idle for longer than the timeout, or something fails.
	for ctx.Err() == nil {
		if !p.serveTCPRequest(ctx, clientConn) {
			return
		}
	}
}

// serveTCPRequest handles one length-prefixed query and reports whether the connection can be reused.
func (p *DNSMITMProxy) serveTCPRequest(ctx context.Context, clientConn net.Conn) bool {
	// Set read timeout for receiving the request (separate from processing timeout)
	_ = clientConn.SetReadDeadline(time.Now().Add(p.timeout))

	// Read length prefix directly with bytes
	lenBuf := make([]byte, 2)
	_, err := io.ReadFull(clientConn, lenBuf)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, io.EOF) {
			var networkErr net.Error
			if errors.As(err, &networkErr) && networkErr.Timeout() {
				log.Debug().Msg("client read timeout")
			} else {
				log.Error().Err(err).Msg("failed to read length")
			}
		}
		return false
	}
	reqLen := int(lenBuf[0])<<8 | int(lenBuf[1])
	if reqLen > maxTCPMsgSize {
		log.Error().Int("length", reqLen).Msg("request too large")
		return false
	}

	req := make([]byte, reqLen)
	_, err = io.ReadFull(clientConn, req)
	if err != nil {
		if ctx.Err() == nil {
			log.Error().Err(err).Msg("failed to read tcp request")
		}
		return false
	}

	// Now that we have the request, create processing timeout context
	reqCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	// Set deadline for processing and response
	if deadline, ok := reqCtx.Deadline(); ok {
		_ = clientConn.SetDeadline(deadline)
	}

	resp, err := p.processReqLimited(reqCtx, clientConn.RemoteAddr(), req, "tcp")
	if err != nil {
		if reqCtx.Err() != nil {
			log.Debug().Msg("request cancelled by context")
			return false
		}
		var networkErr net.Error
		if errors.As(err, &networkErr) && networkErr.Timeout() {
			log.Warn().Err(err).Msg("connection deadline exceeded")
		} else {
			log.Error().Err(err).Msg("failed to process request")
		}
		return false
	}

	// Write length prefix directly with bytes
	respLenBuf := []byte{byte(len(resp) >> 8), byte(len(resp))}
	_, err = clientConn.Write(respLenBuf)
	if err != nil {
		if reqCtx.Err() == nil {
			log.Error().Err(err).Msg("failed to send length")
		}
		return false
	}
	_, err = clientConn.Write(resp)
	if err != nil {
		if reqCtx.Err() == nil {
			log.Error().Err(err).Msg("failed to send response")
		}
		return false
	}
	return true
}

func (p *DNSMITMProxy) ListenTCP(ctx context.Context, addr *net.TCPAddr) error {
	return p.ListenTCPReady(ctx, addr, nil)
}

// ListenTCPReady announces a bound listener before serving.
func (p *DNSMITMProxy) ListenTCPReady(ctx context.Context, addr *net.TCPAddr, ready func()) error {
	listener, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen tcp port: %v", err)
	}
	defer func() { _ = listener.Close() }()

	// Close listener when context is cancelled
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	if ready != nil {
		ready()
	}

	for {
		conn, err := listener.Accept()
		if err != nil {
			// Check if context is done
			if ctx.Err() != nil {
				return nil
			}

			log.Error().Err(err).Msg("tcp connection error")
			continue
		}

		// Acquire a connection slot
		select {
		case p.tcpConns <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			return nil
		}

		go func() {
			defer func() { <-p.tcpConns }()
			p.handleTCPConnection(ctx, conn)
		}()
	}
}

type udpReader func(buf []byte) (n int, dst net.IP, ifIndex int, clientAddr net.Addr, err error)
type udpWriter func(resp []byte, dst net.IP, ifIndex int, clientAddr *net.UDPAddr) error

func (p *DNSMITMProxy) handleUDPConnection(ctx context.Context, write udpWriter, requestedAddr net.IP, clientAddr *net.UDPAddr, req []byte, ifIndex int) {
	// Create context with timeout for this request
	reqCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	resp, err := p.processReq(reqCtx, clientAddr, req, "udp")
	if err != nil {
		if reqCtx.Err() != nil {
			log.Debug().Msg("request cancelled by context")
			return
		}
		var networkErr net.Error
		if errors.As(err, &networkErr) && networkErr.Timeout() {
			log.Warn().Err(err).Msg("connection deadline exceeded")
		} else {
			log.Error().Err(err).Msg("failed to process request")
		}
		return
	}

	if err := write(resp, requestedAddr, ifIndex, clientAddr); err != nil {
		log.Error().Err(err).Msg("failed to send response")
		return
	}
}

func (p *DNSMITMProxy) ListenUDP(ctx context.Context, addr *net.UDPAddr) error {
	return p.ListenUDPReady(ctx, addr, false, nil)
}

// ListenUDPReady announces readiness only after all required sockets are bound.
func (p *DNSMITMProxy) ListenUDPReady(ctx context.Context, addr *net.UDPAddr, requireIPv6 bool, ready func()) error {
	announce := func() {
		if ready != nil {
			ready()
		}
	}
	var ip net.IP
	var port int
	if addr != nil {
		ip = addr.IP
		port = addr.Port
	}

	// Explicit IPv4 (including 0.0.0.0): use udp4 so Go does not open a dual-stack AF_INET6 socket.
	if ip != nil && ip.To4() != nil {
		conn, read, write, err := listenUDP4(addr)
		if err != nil {
			return err
		}
		announce()
		p.serveUDP(ctx, conn, read, write)
		return nil
	}

	// Explicit non-wildcard IPv6 (e.g. ::1, fd00::1).
	if ip != nil && !ip.IsUnspecified() {
		conn, read, write, err := listenUDP6(addr)
		if err != nil {
			return err
		}
		announce()
		p.serveUDP(ctx, conn, read, write)
		return nil
	}

	// Wildcard ([::] or nil): bind separate udp4 and udp6 (IPV6_V6ONLY=1) sockets so IPv4 always
	// uses native AF_INET + IP_PKTINFO; older Linux kernels (3.4) do not emit IPV6_PKTINFO for
	// IPv4-mapped packets on a dual-stack socket.
	conn4, read4, write4, err := listenUDP4(&net.UDPAddr{IP: net.IPv4zero, Port: port})
	if err != nil {
		return err
	}
	if port == 0 {
		port = conn4.LocalAddr().(*net.UDPAddr).Port
	}

	conn6, read6, write6, err := listenUDP6(&net.UDPAddr{IP: net.IPv6zero, Port: port})
	if err != nil {
		if isIPv6Unsupported(err) && !requireIPv6 {
			log.Warn().Err(err).Msg("IPv6 UDP listener unavailable, serving DNS over IPv4 only")
			announce()
			p.serveUDP(ctx, conn4, read4, write4)
			return nil
		}
		_ = conn4.Close()
		return err
	}

	announce()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		p.serveUDP(ctx, conn4, read4, write4)
	}()
	go func() {
		defer wg.Done()
		p.serveUDP(ctx, conn6, read6, write6)
	}()
	wg.Wait()
	return nil
}

func listenUDP4(addr *net.UDPAddr) (*net.UDPConn, udpReader, udpWriter, error) {
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to listen udp4 port: %w", err)
	}
	pconn := ipv4.NewPacketConn(conn)
	if err := pconn.SetControlMessage(ipv4.FlagDst|ipv4.FlagInterface, true); err != nil {
		_ = conn.Close()
		return nil, nil, nil, fmt.Errorf("failed to enable control message for IPv4: %w", err)
	}
	read := func(buf []byte) (int, net.IP, int, net.Addr, error) {
		n, cm, clientAddr, err := pconn.ReadFrom(buf)
		if err != nil || cm == nil {
			return n, nil, 0, clientAddr, err
		}
		return n, cm.Dst.To4(), cm.IfIndex, clientAddr, nil
	}
	write := func(resp []byte, dst net.IP, ifIndex int, clientAddr *net.UDPAddr) error {
		_, err := pconn.WriteTo(resp, &ipv4.ControlMessage{Src: dst, IfIndex: ifIndex}, clientAddr)
		return err
	}
	return conn, read, write, nil
}

func listenUDP6(addr *net.UDPAddr) (*net.UDPConn, udpReader, udpWriter, error) {
	conn, err := net.ListenUDP("udp6", addr)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to listen udp6 port: %w", err)
	}
	pconn := ipv6.NewPacketConn(conn)
	if err := pconn.SetControlMessage(ipv6.FlagDst|ipv6.FlagInterface, true); err != nil {
		_ = conn.Close()
		return nil, nil, nil, fmt.Errorf("failed to enable control message for IPv6: %w", err)
	}
	read := func(buf []byte) (int, net.IP, int, net.Addr, error) {
		n, cm, clientAddr, err := pconn.ReadFrom(buf)
		if err != nil || cm == nil {
			return n, nil, 0, clientAddr, err
		}
		return n, cm.Dst, cm.IfIndex, clientAddr, nil
	}
	write := func(resp []byte, dst net.IP, ifIndex int, clientAddr *net.UDPAddr) error {
		_, err := pconn.WriteTo(resp, &ipv6.ControlMessage{Src: dst, IfIndex: ifIndex}, clientAddr)
		return err
	}
	return conn, read, write, nil
}

func isIPv6Unsupported(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EPROTONOSUPPORT) ||
		errors.Is(err, syscall.EADDRNOTAVAIL)
}

func (p *DNSMITMProxy) serveUDP(ctx context.Context, conn *net.UDPConn, read udpReader, write udpWriter) {
	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	for {
		bufPtr := p.bufferPool.Get().(*[]byte)
		buf := *bufPtr

		n, requestedAddr, ifIndex, clientAddr, err := read(buf)
		if err != nil {
			p.bufferPool.Put(bufPtr)

			// Check if context is done
			if ctx.Err() != nil {
				return
			}

			log.Error().Err(err).Msg("failed to read udp request")
			continue
		}

		// Copy request data
		req := make([]byte, n)
		copy(req, buf[:n])
		p.bufferPool.Put(bufPtr)

		clientUDPAddr, ok := clientAddr.(*net.UDPAddr)
		if !ok {
			log.Error().Msg("client addr is not a UDPAddr")
			continue
		}
		if requestedAddr == nil {
			log.Error().Msg("no destination IP in control message")
			continue
		}

		// Acquire semaphore
		select {
		case p.semaphore <- struct{}{}:
		case <-ctx.Done():
			return
		}

		go func() {
			defer func() { <-p.semaphore }()
			p.handleUDPConnection(ctx, write, requestedAddr, clientUDPAddr, req, ifIndex)
		}()
	}
}
