package dnsMITMProxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func packQuery(t *testing.T, name string) []byte {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(name, dns.TypeA)
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProcessReqHookBranches(t *testing.T) {
	var seenQuestion string
	addr := freeTCPAddr(t)
	started := make(chan struct{})
	srv := &dns.Server{
		Addr: addr.String(), Net: "tcp", NotifyStartedFunc: func() { close(started) },
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			seenQuestion = r.Question[0].Name
			m := new(dns.Msg)
			m.SetReply(r)
			m.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP("192.0.2.1"),
			}}
			_ = w.WriteMsg(m)
		}),
	}
	go func() { _ = srv.ListenAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })

	p := NewDNSMITMProxy(addr.String(), 2, 2, time.Second)
	defer p.Close()

	wire := packQuery(t, "orig.example.")

	// 1. Pre-cancelled context
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.processReq(cctx, nil, wire, "tcp"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled err = %v", err)
	}

	// 2. Malformed DNS request with RequestHook set
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, nil
	}
	if _, err := p.processReq(context.Background(), nil, []byte{1, 2}, "tcp"); err == nil {
		t.Fatal("malformed DNS wire succeeded")
	}

	// 3. RequestHook returns error
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, nil, errors.New("hook denied")
	}
	if _, err := p.processReq(context.Background(), nil, wire, "tcp"); err == nil {
		t.Fatal("RequestHook error ignored")
	}

	// 4. RequestHook returns local response (bypasses upstream)
	p.RequestHook = func(_ net.Addr, req dns.Msg, _ string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		local := new(dns.Msg)
		local.SetRcode(&req, dns.RcodeNameError)
		return nil, local, nil, nil
	}
	raw, err := p.processReq(context.Background(), nil, wire, "tcp")
	if err != nil {
		t.Fatalf("local resp: %v", err)
	}
	var got dns.Msg
	if err := got.Unpack(raw); err != nil || got.Rcode != dns.RcodeNameError {
		t.Fatalf("local resp decoded = (%v, rcode=%d)", err, got.Rcode)
	}

	// 5. RequestHook modifies request AND ResponseHook modifies response
	p.RequestHook = func(_ net.Addr, req dns.Msg, _ string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		modReq := req.Copy()
		modReq.SetQuestion("rewritten.example.", dns.TypeA)
		return modReq, nil, func(resp *dns.Msg) (*dns.Msg, error) {
			modResp := resp.Copy()
			modResp.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: "rewritten.example.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 10},
				A:   net.ParseIP("198.51.100.9"),
			}}
			return modResp, nil
		}, nil
	}
	raw, err = p.processReq(context.Background(), nil, wire, "tcp")
	if err != nil {
		t.Fatalf("modified req/resp: %v", err)
	}
	if seenQuestion != "rewritten.example." {
		t.Fatalf("upstream saw %q, want rewritten.example.", seenQuestion)
	}
	if err := got.Unpack(raw); err != nil || len(got.Answer) != 1 || got.Answer[0].(*dns.A).A.String() != "198.51.100.9" {
		t.Fatalf("modified resp = %v, %v", got.Answer, err)
	}

	// 6. ResponseHook returns error
	p.RequestHook = func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, ResponseHook, error) {
		return nil, nil, func(*dns.Msg) (*dns.Msg, error) {
			return nil, errors.New("resp hook fail")
		}, nil
	}
	if _, err := p.processReq(context.Background(), nil, wire, "tcp"); err == nil {
		t.Fatal("ResponseHook error ignored")
	}
}

func TestConnPoolEdgeCases(t *testing.T) {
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
				buf := make([]byte, 16)
				_, _ = conn.Read(buf)
				_ = conn.Close()
			}(c)
		}
	}()

	pool := newConnPool("tcp", l.Addr().String(), 1)
	c1, err := pool.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c2, err := pool.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Put first fills capacity=1, second closes overflow conn.
	pool.Put(c1)
	pool.Put(c2)

	// Cancelled context fails before dial/get.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pool.Get(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get cancelled = %v", err)
	}

	// Close drains pool and is idempotent; Get/Put after Close fail/close safely.
	pool.Close()
	pool.Close()
	if _, err := pool.Get(context.Background()); err == nil {
		t.Fatal("Get on closed pool succeeded")
	}
	c3, _ := net.Dial("tcp", l.Addr().String())
	pool.Put(c3)
}

func TestTCPAndUDPEdgeCases(t *testing.T) {
	// Upstream that immediately closes TCP connections -> exercises upstream read error path.
	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer deadListener.Close()
	go func() {
		for {
			c, err := deadListener.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	p := NewDNSMITMProxy(deadListener.Addr().String(), 1, 1, 100*time.Millisecond)
	defer p.Close()

	if _, err := p.requestUpstreamDNS(context.Background(), packQuery(t, "a.test."), "tcp"); err == nil {
		t.Fatal("expected upstream EOF error")
	}

	// serveTCPRequest with truncated length / EOF / timeout via net.Pipe.
	c1, s1 := net.Pipe()
	_ = c1.Close()
	if p.serveTCPRequest(context.Background(), s1) {
		t.Error("serveTCPRequest on closed conn returned true")
	}
	_ = s1.Close()

	// Truncated TCP body (advertises 10 bytes, closes after 2).
	c2, s2 := net.Pipe()
	go func() {
		_, _ = c2.Write([]byte{0, 10, 1, 2})
		_ = c2.Close()
	}()
	if p.serveTCPRequest(context.Background(), s2) {
		t.Error("serveTCPRequest on truncated body returned true")
	}
	_ = s2.Close()

	// Client idle timeout on TCP.
	c3, s3 := net.Pipe()
	defer c3.Close()
	if p.serveTCPRequest(context.Background(), s3) {
		t.Error("serveTCPRequest on idle timeout returned true")
	}
	_ = s3.Close()

	// isIPv6Unsupported classification
	for _, err := range []error{syscall.EAFNOSUPPORT, syscall.EPROTONOSUPPORT, syscall.EADDRNOTAVAIL} {
		if !isIPv6Unsupported(fmt.Errorf("wrap: %w", err)) {
			t.Errorf("isIPv6Unsupported(%v) = false", err)
		}
	}
	if isIPv6Unsupported(errors.New("other")) {
		t.Error("isIPv6Unsupported(other) = true")
	}

	// Explicit IPv4 UDP listener path (ListenUDP with 127.0.0.1).
	if runtime.GOOS != "windows" {
		upstream := startUDPUpstream(t)
		up := NewDNSMITMProxy(upstream.String(), 2, 2, time.Second)
		defer up.Close()
		ctx, cancel := context.WithCancel(context.Background())
		port := freeUDPPort(t)
		errCh := make(chan error, 1)
		go func() { errCh <- up.ListenUDP(ctx, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}) }()

		client := &dns.Client{Net: "udp", Timeout: time.Second}
		m := new(dns.Msg)
		m.SetQuestion("v4only.test.", dns.TypeA)
		target := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		var r *dns.Msg
		for range 25 {
			r, _, err = client.Exchange(m, target)
			if err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		if listenErr := <-errCh; listenErr != nil {
			t.Fatalf("ListenUDP v4 error: %v", listenErr)
		}
		if err != nil || len(r.Answer) != 1 {
			t.Fatalf("UDP v4 query = (%v, %v)", r, err)
		}
	}
}
