package dnsMITMProxy

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type errConn struct {
	net.Conn
	readBuf    []byte
	readPos    int
	writeErrAt int
	writes     int
	deadline   bool
}

func (c *errConn) Read(p []byte) (int, error) {
	if c.readPos >= len(c.readBuf) {
		return 0, errors.New("eof")
	}
	n := copy(p, c.readBuf[c.readPos:])
	c.readPos += n
	return n, nil
}

func (c *errConn) Write(p []byte) (int, error) {
	c.writes++
	if c.writes == c.writeErrAt {
		return 0, errors.New("write failed")
	}
	return len(p), nil
}

func (c *errConn) Close() error                       { return nil }
func (c *errConn) LocalAddr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53} }
func (c *errConn) RemoteAddr() net.Addr               { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 54321} }
func (c *errConn) SetDeadline(time.Time) error        { c.deadline = true; return nil }
func (c *errConn) SetReadDeadline(time.Time) error    { return nil }
func (c *errConn) SetWriteDeadline(time.Time) error   { return nil }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestHandleUDPConnectionAndServeUDPEdgeCases(t *testing.T) {
	p := NewDNSMITMProxy("127.0.0.1:1", 1, 1, 50*time.Millisecond)
	defer p.Close()

	client := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
	dst := net.IPv4(127, 0, 0, 1)
	wire := packQuery(t, "udp.test.")

	// 1. Context already cancelled -> handleUDPConnection exits cleanly.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.handleUDPConnection(cctx, func([]byte, net.IP, int, *net.UDPAddr) error {
		t.Error("write should not be called on cancelled context")
		return nil
	}, dst, client, wire, 1)

	// 2. RequestHook returns network timeout error & generic error.
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, timeoutErr{}
	}
	p.handleUDPConnection(context.Background(), func([]byte, net.IP, int, *net.UDPAddr) error {
		t.Error("write should not be called on error")
		return nil
	}, dst, client, wire, 1)

	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, errors.New("boom")
	}
	p.handleUDPConnection(context.Background(), func([]byte, net.IP, int, *net.UDPAddr) error {
		return nil
	}, dst, client, wire, 1)

	// 3. Local reply succeeds, write returns error.
	p.RequestHook = func(_ net.Addr, req dns.Msg, _ string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		r := new(dns.Msg)
		r.SetReply(&req)
		return nil, r, nil, nil
	}
	var writeCalled bool
	p.handleUDPConnection(context.Background(), func([]byte, net.IP, int, *net.UDPAddr) error {
		writeCalled = true
		return errors.New("send failed")
	}, dst, client, wire, 1)
	if !writeCalled {
		t.Error("expected write to be invoked")
	}

	// 4. serveUDP edge cases: read error, non-UDPAddr, nil dst IP, semaphore cancel.
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	// Saturate semaphore (cap 1) so the final valid packet hits ctx.Done while waiting on semaphore.
	p.semaphore <- struct{}{}
	step := 0
	var mu sync.Mutex
	read := func(buf []byte) (int, net.IP, int, net.Addr, error) {
		mu.Lock()
		step++
		s := step
		mu.Unlock()
		switch s {
		case 1:
			return 0, nil, 0, nil, errors.New("transient read err")
		case 2:
			copy(buf, wire)
			return len(wire), dst, 1, &net.TCPAddr{IP: dst, Port: 1234}, nil // non-UDPAddr
		case 3:
			copy(buf, wire)
			return len(wire), nil, 1, client, nil // nil dst
		case 4:
			copy(buf, wire)
			go func() {
				time.Sleep(10 * time.Millisecond)
				stop()
			}()
			return len(wire), dst, 1, client, nil
		default:
			return 0, nil, 0, nil, net.ErrClosed
		}
	}
	p.serveUDP(ctx, conn, read, func([]byte, net.IP, int, *net.UDPAddr) error { return nil })
	<-p.semaphore
}

func TestServeTCPRequestWriteAndErrorPaths(t *testing.T) {
	p := NewDNSMITMProxy("127.0.0.1:1", 1, 2, 100*time.Millisecond)
	defer p.Close()

	wire := packQuery(t, "tcp.test.")
	framed := append([]byte{byte(len(wire) >> 8), byte(len(wire))}, wire...)

	// 1. processReq returns timeoutErr -> serveTCPRequest returns false.
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, timeoutErr{}
	}
	if p.serveTCPRequest(context.Background(), &errConn{readBuf: framed}) {
		t.Error("expected false on timeout error")
	}

	// 2. processReq returns generic error -> false.
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, errors.New("boom")
	}
	if p.serveTCPRequest(context.Background(), &errConn{readBuf: framed}) {
		t.Error("expected false on generic error")
	}

	// 3. processReq cancelled via context -> false.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if p.serveTCPRequest(cctx, &errConn{readBuf: framed}) {
		t.Error("expected false on cancelled ctx")
	}

	// 4. Write length error (1st Write) & write payload error (2nd Write).
	p.RequestHook = func(_ net.Addr, req dns.Msg, _ string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		r := new(dns.Msg)
		r.SetReply(&req)
		return nil, r, nil, nil
	}
	if p.serveTCPRequest(context.Background(), &errConn{readBuf: framed, writeErrAt: 1}) {
		t.Error("expected false on length write error")
	}
	if p.serveTCPRequest(context.Background(), &errConn{readBuf: framed, writeErrAt: 2}) {
		t.Error("expected false on payload write error")
	}
	if !p.serveTCPRequest(context.Background(), &errConn{readBuf: framed}) {
		t.Error("expected true on successful TCP request")
	}
}

func TestRequestUpstreamTCPErrorsAndListeners(t *testing.T) {
	// Upstream sends 2-byte length=100 then closes -> triggers short body read error.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 512)
				_, _ = conn.Read(buf)
				_, _ = conn.Write([]byte{0, 100, 1, 2})
			}(c)
		}
	}()

	p := NewDNSMITMProxy(l.Addr().String(), 1, 1, 200*time.Millisecond)
	defer p.Close()
	// Context with explicit deadline exercises ctx.Deadline() branch.
	dctx, dcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer dcancel()
	if _, err := p.requestUpstreamDNS(dctx, packQuery(t, "short.test."), "tcp"); err == nil {
		t.Fatal("expected short TCP response error")
	}

	// UDP upstream read timeout.
	blackholeUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer blackholeUDP.Close()
	pUDP := NewDNSMITMProxy(blackholeUDP.LocalAddr().String(), 1, 1, 30*time.Millisecond)
	defer pUDP.Close()
	if _, err := pUDP.requestUpstreamDNS(context.Background(), packQuery(t, "timeout.test."), "udp"); err == nil {
		t.Fatal("expected UDP upstream timeout error")
	}

	// ListenTCP & ListenUDP bind errors (invalid IP).
	badIP := net.ParseIP("192.0.2.254")
	if err := p.ListenTCP(context.Background(), &net.TCPAddr{IP: badIP, Port: 1}); err == nil {
		t.Fatal("expected ListenTCP bind error")
	}
	if err := p.ListenUDP(context.Background(), &net.UDPAddr{IP: badIP, Port: 1}); err == nil {
		t.Fatal("expected ListenUDP bind error")
	}

	// Explicit IPv6 and wildcard (nil) UDP listeners on Linux.
	if runtime.GOOS != "windows" {
		if l6, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback, Port: 0}); err == nil {
			port6 := l6.LocalAddr().(*net.UDPAddr).Port
			_ = l6.Close()

			upstream := startUDPUpstream(t)
			p6 := NewDNSMITMProxy(upstream.String(), 1, 2, time.Second)
			defer p6.Close()

			ctx6, cancel6 := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func() { errCh <- p6.ListenUDP(ctx6, &net.UDPAddr{IP: net.IPv6loopback, Port: port6}) }()

			client := &dns.Client{Net: "udp", Timeout: time.Second}
			m := new(dns.Msg)
			m.SetQuestion("v6only.test.", dns.TypeA)
			target := net.JoinHostPort("::1", strconv.Itoa(port6))
			var r *dns.Msg
			for range 25 {
				r, _, err = client.Exchange(m, target)
				if err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel6()
			if lerr := <-errCh; lerr != nil {
				t.Fatalf("ListenUDP v6 error: %v", lerr)
			}
			if err != nil || len(r.Answer) != 1 {
				t.Fatalf("UDP v6 query = (%v, %v)", r, err)
			}

			// Wildcard nil addr binds dual udp4 + udp6 sockets on ephemeral port.
			ctxW, cancelW := context.WithCancel(context.Background())
			wErr := make(chan error, 1)
			go func() { wErr <- p6.ListenUDP(ctxW, nil) }()
			time.Sleep(25 * time.Millisecond)
			cancelW()
			if err := <-wErr; err != nil {
				t.Fatalf("ListenUDP wildcard error: %v", err)
			}
		}
		// Explicit IPv6 bind error (unassignable address).
		if err := p.ListenUDP(context.Background(), &net.UDPAddr{IP: net.ParseIP("2001:db8::9999"), Port: 1}); err == nil {
			t.Fatal("expected ListenUDP IPv6 bind error")
		}
	}
}

type failDeadlineConn struct {
	errConn
	deadlineErr error
	readErr     error
}

func (c *failDeadlineConn) SetDeadline(time.Time) error { return c.deadlineErr }
func (c *failDeadlineConn) Read(p []byte) (int, error) {
	if c.readErr != nil {
		return 0, c.readErr
	}
	return c.errConn.Read(p)
}

func TestMITMProxyAdditionalErrorPaths(t *testing.T) {
	// 1. Upstream dial error (closed TCP port).
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	p := NewDNSMITMProxy(closedAddr, 2, 1, 100*time.Millisecond)
	defer p.Close()
	wire := packQuery(t, "err.test.")
	if _, err := p.requestUpstreamDNS(context.Background(), wire, "tcp"); err == nil {
		t.Fatal("expected dial error")
	}

	// 2. SetDeadline error, TCP length write error, and TCP length read error via pooled conns.
	p.tcpConnPool.Put(&failDeadlineConn{deadlineErr: errors.New("deadline fail")})
	if _, err := p.requestUpstreamDNS(context.Background(), wire, "tcp"); err == nil {
		t.Fatal("expected SetDeadline error")
	}
	p.tcpConnPool.Put(&errConn{writeErrAt: 1})
	if _, err := p.requestUpstreamDNS(context.Background(), wire, "tcp"); err == nil {
		t.Fatal("expected write length error")
	}
	p.tcpConnPool.Put(&errConn{}) // immediate EOF on Read -> read length error
	if _, err := p.requestUpstreamDNS(context.Background(), wire, "tcp"); err == nil {
		t.Fatal("expected read length error")
	}

	// 3. processReq pack errors (local modifiedResp, modifiedReq, onResponse modifiedResp),
	// upstream error invoking onResponse(nil), and malformed upstream reply unpack error.
	badLabel := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa." // 68-char label fails dns.Pack
	unpackable := &dns.Msg{
		Question: []dns.Question{{Name: badLabel, Qtype: dns.TypeA, Qclass: dns.ClassINET}},
	}
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, unpackable, nil, nil
	}
	if _, err := p.processReq(context.Background(), nil, wire, "tcp"); err == nil {
		t.Fatal("expected modifiedResp pack error")
	}
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return unpackable, nil, nil, nil
	}
	if _, err := p.processReq(context.Background(), nil, wire, "tcp"); err == nil {
		t.Fatal("expected modifiedReq pack error")
	}
	var notifiedNil bool
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, func(m *dns.Msg) (*dns.Msg, error) {
			notifiedNil = m == nil
			return nil, nil
		}, nil
	}
	if _, err := p.processReq(context.Background(), nil, wire, "tcp"); err == nil || !notifiedNil {
		t.Fatalf("expected upstream error with onResponse(nil): err=%v notifiedNil=%v", err, notifiedNil)
	}

	// Garbage upstream UDP response triggers respMsg.Unpack error.
	badUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer badUDP.Close()
	go func() {
		buf := make([]byte, 512)
		for {
			_, addr, err := badUDP.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = badUDP.WriteToUDP([]byte{0xff, 0xff, 0xff}, addr)
		}
	}()
	pBad := NewDNSMITMProxy(badUDP.LocalAddr().String(), 1, 1, 200*time.Millisecond)
	defer pBad.Close()
	pBad.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, func(*dns.Msg) (*dns.Msg, error) { return nil, nil }, nil
	}
	if _, err := pBad.processReq(context.Background(), nil, wire, "udp"); err == nil {
		t.Fatal("expected malformed upstream response unpack error")
	}

	// Valid upstream UDP response + unpackable response from onResponse hook.
	goodUpstream := startUDPUpstream(t)
	pGood := NewDNSMITMProxy(goodUpstream.String(), 1, 1, time.Second)
	defer pGood.Close()
	pGood.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, func(*dns.Msg) (*dns.Msg, error) { return unpackable, nil }, nil
	}
	if _, err := pGood.processReq(context.Background(), nil, wire, "udp"); err == nil {
		t.Fatal("expected response hook pack error")
	}

	// 4. serveTCPRequest non-EOF non-timeout read error.
	if p.serveTCPRequest(context.Background(), &failDeadlineConn{readErr: errors.New("connection reset")}) {
		t.Error("expected false on non-EOF read error")
	}

	// 5. ListenTCP context cancellation while waiting for saturated tcpConns slot.
	lnProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpPort := lnProbe.Addr().(*net.TCPAddr).Port
	_ = lnProbe.Close()

	pTCP := NewDNSMITMProxy(goodUpstream.String(), 1, 1, time.Second)
	defer pTCP.Close()
	for range cap(pTCP.tcpConns) {
		pTCP.tcpConns <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- pTCP.ListenTCP(ctx, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: tcpPort})
	}()
	var c net.Conn
	for range 40 {
		c, err = net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(tcpPort)), 50*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		cancel()
		t.Fatalf("dial ListenTCP: %v", err)
	}
	defer c.Close()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-listenErr; err != nil {
		t.Fatalf("ListenTCP returned error: %v", err)
	}
	for range cap(pTCP.tcpConns) {
		<-pTCP.tcpConns
	}
}
