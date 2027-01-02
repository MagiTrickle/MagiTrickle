package dnsMITMProxy

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func freeTCPAddr(t *testing.T) *net.TCPAddr {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr)
}

// startUpstream runs a DNS server over TCP that answers every query with 192.0.2.1.
func startUpstream(t *testing.T) *net.TCPAddr {
	t.Helper()
	addr := freeTCPAddr(t)
	started := make(chan struct{})
	srv := &dns.Server{Addr: addr.String(), Net: "tcp", NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.1")}}
			_ = w.WriteMsg(m)
		})}
	go func() { _ = srv.ListenAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return addr
}

func startProxy(t *testing.T, upstream *net.TCPAddr, maxConcurrent uint, timeout time.Duration) *net.TCPAddr {
	t.Helper()
	p := NewDNSMITMProxy(upstream.String(), 2, maxConcurrent, timeout)
	t.Cleanup(func() { _ = p.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr := freeTCPAddr(t)
	go func() { _ = p.ListenTCP(ctx, addr) }()
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", addr.String()); err == nil {
			_ = c.Close()
			return addr
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("proxy did not start")
	return nil
}

func exchangeOn(t *testing.T, conn *dns.Conn, name string) {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(name, dns.TypeA)
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if err := conn.WriteMsg(m); err != nil {
		t.Fatalf("write: %v", err)
	}
	r, err := conn.ReadMsg()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("answer: %v", r.Answer)
	}
}

// A connection that waits for its next query must not occupy a request slot: with a single slot, a second client
// still gets served while the first one sits idle on an open connection.
func TestIdleTCPConnectionDoesNotHoldARequestSlot(t *testing.T) {
	proxy := startProxy(t, startUpstream(t), 1, 3*time.Second)

	idle, err := dns.DialTimeout("tcp", proxy.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	exchangeOn(t, idle, "first.example.") // the connection stays open and idle afterwards

	other, err := dns.DialTimeout("tcp", proxy.String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	exchangeOn(t, other, "second.example.")

	// The idle connection is still usable: several queries per connection are served.
	exchangeOn(t, idle, "third.example.")
}

func TestListenTCPStopsImmediatelyOnCancel(t *testing.T) {
	p := NewDNSMITMProxy("127.0.0.1:53", 1, 1, time.Second)
	t.Cleanup(func() { _ = p.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	addr := freeTCPAddr(t)
	errCh := make(chan error, 1)
	go func() { errCh <- p.ListenTCP(ctx, addr) }()

	for range 50 {
		if c, err := net.Dial("tcp", addr.String()); err == nil {
			_ = c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ListenTCP returned error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("ListenTCP did not stop promptly after context cancellation")
	}
}

func startUDPUpstream(t *testing.T) *net.UDPAddr {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	addr := conn.LocalAddr().(*net.UDPAddr)
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: conn, NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.1")}}
			_ = w.WriteMsg(m)
		})}
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return addr
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func TestListenUDPDualStackServesIPv4AndIPv6(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("x/net/ipv4 SetControlMessage is not implemented on Windows")
	}

	upstream := startUDPUpstream(t)
	p := NewDNSMITMProxy(upstream.String(), 2, 4, 2*time.Second)
	t.Cleanup(func() { _ = p.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	port := freeUDPPort(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- p.ListenUDP(ctx, &net.UDPAddr{IP: net.IPv6zero, Port: port})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("ListenUDP returned error: %v", err)
		}
	})

	client := &dns.Client{Net: "udp", Timeout: time.Second}
	query := func(host string) {
		t.Helper()
		m := new(dns.Msg)
		m.SetQuestion("example.test.", dns.TypeA)
		target := net.JoinHostPort(host, strconv.Itoa(port))
		var r *dns.Msg
		var err error
		for range 25 {
			r, _, err = client.Exchange(m, target)
			if err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("UDP query to %s failed: %v", target, err)
		}
		if len(r.Answer) != 1 {
			t.Fatalf("UDP query to %s: answer = %v", target, r.Answer)
		}
	}

	query("127.0.0.1")
	if c, err := net.Dial("udp6", "[::1]:1"); err == nil {
		_ = c.Close()
		query("::1")
	}
}

// A transport failure has no DNS reply to pass to the recording hook.
// Complete the request once, without changing the error sent to the caller.
func TestResponseHookCompletesOnce(t *testing.T) {
	addr := startUpstream(t)
	proxy := NewDNSMITMProxy(addr.String(), 1, 1, time.Second)
	defer proxy.Close()
	query := new(dns.Msg).SetQuestion("example.org.", dns.TypeTXT)
	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		proxy.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
			if cancelled {
				cancel()
			}
			return nil, nil, func(response *dns.Msg) (*dns.Msg, error) {
				calls++
				if (response == nil) != cancelled {
					t.Errorf("cancelled=%v, reply=%v", cancelled, response)
				}
				return nil, nil
			}, nil
		}
		_, err := proxy.processReq(ctx, nil, wire, "tcp")
		cancel()
		if calls != 1 || (cancelled && err != context.Canceled) || (!cancelled && err != nil) {
			t.Fatalf("cancelled=%v: hook calls=%d, error=%v", cancelled, calls, err)
		}
	}
}

func TestRawRequestHookFastPathAndCompletion(t *testing.T) {
	addr := startUpstream(t)
	proxy := NewDNSMITMProxy(addr.String(), 2, 2, time.Second)
	defer proxy.Close()

	reqCalls := 0
	proxy.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		reqCalls++
		return nil, nil, nil, nil
	}

	rawRespCalls := 0
	proxy.RawRequestHook = func(_ net.Addr, req []byte, _ string) (bool, []byte, RawResponseHook, error) {
		return true, nil, func(resp []byte) ([]byte, error) {
			rawRespCalls++
			return nil, nil
		}, nil
	}

	query := new(dns.Msg).SetQuestion("fast.example.", dns.TypeA)
	wire, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}

	respWire, err := proxy.processReq(context.Background(), nil, wire, "tcp")
	if err != nil {
		t.Fatalf("processReq: %v", err)
	}
	if reqCalls != 0 || rawRespCalls != 1 {
		t.Fatalf("reqCalls=%d rawRespCalls=%d, want 0 and 1", reqCalls, rawRespCalls)
	}
	var parsed dns.Msg
	if err := parsed.Unpack(respWire); err != nil || len(parsed.Answer) != 1 {
		t.Fatalf("parsed response: err=%v answers=%v", err, parsed.Answer)
	}

	// Cancelled context after RawRequestHook must still invoke RawResponseHook(nil) once.
	ctx, cancel := context.WithCancel(context.Background())
	nilCalls := 0
	proxy.RawRequestHook = func(net.Addr, []byte, string) (bool, []byte, RawResponseHook, error) {
		cancel()
		return true, nil, func(resp []byte) ([]byte, error) {
			if resp == nil {
				nilCalls++
			}
			return nil, nil
		}, nil
	}
	if _, err := proxy.processReq(ctx, nil, wire, "tcp"); err != context.Canceled {
		t.Fatalf("cancelled err = %v, want context.Canceled", err)
	}
	if nilCalls != 1 {
		t.Fatalf("nilCalls = %d, want 1", nilCalls)
	}
}
