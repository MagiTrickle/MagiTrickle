package dnsNFQueue

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	nfqueue "github.com/florianl/go-nfqueue/v2"
	"github.com/miekg/dns"
)

func testInterceptor(maxConcurrent int, hook Hook, verdictFn func(uint32, []byte) error) *Interceptor {
	ctx, cancel := context.WithCancel(context.Background())
	return &Interceptor{
		hook:      hook,
		ctx:       ctx,
		cancel:    cancel,
		errs:      make(chan error, 1),
		sem:       make(chan struct{}, maxConcurrent),
		verdictFn: verdictFn,
	}
}

func nfAttr(id uint32, pkt []byte) nfqueue.Attribute {
	return nfqueue.Attribute{PacketID: &id, Payload: &pkt}
}

func TestInterceptorProcessesPacketsConcurrently(t *testing.T) {
	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	var verdicts atomic.Int32
	done := make(chan struct{})
	ic := testInterceptor(4, func(_ net.Addr, _ *dns.Msg, _ string, _ bool) *dns.Msg {
		if calls.Add(1) == 1 {
			close(firstEntered)
			<-releaseFirst
		} else {
			close(secondEntered)
		}
		return nil
	}, func(_ uint32, _ []byte) error {
		if verdicts.Add(1) == 2 {
			close(done)
		}
		return nil
	})
	defer ic.Close()

	pkt := udpPacket(server4, client4, response(t, "example.com. 60 IN A 203.0.113.1"), false)
	if ret := ic.handle(nfAttr(1, pkt)); ret != 0 {
		t.Fatalf("handle(1) = %d, want 0", ret)
	}
	<-firstEntered

	if ret := ic.handle(nfAttr(2, pkt)); ret != 0 {
		t.Fatalf("handle(2) = %d, want 0", ret)
	}
	select {
	case <-secondEntered:
	case <-time.After(time.Second):
		close(releaseFirst)
		t.Fatal("second packet did not enter hook while first was blocked")
	}

	close(releaseFirst)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("verdicts did not complete")
	}
}

func TestInterceptorRespectsLimitAndSerializesVerdicts(t *testing.T) {
	const (
		limit = 4
		total = 16
	)
	var inHook, maxHook atomic.Int32
	var inVerdict, concurrentVerdicts, verdictCount atomic.Int32

	ic := testInterceptor(limit, func(_ net.Addr, _ *dns.Msg, _ string, _ bool) *dns.Msg {
		cur := inHook.Add(1)
		for {
			prev := maxHook.Load()
			if cur <= prev || maxHook.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		inHook.Add(-1)
		return nil
	}, func(_ uint32, _ []byte) error {
		if inVerdict.Add(1) > 1 {
			concurrentVerdicts.Add(1)
		}
		time.Sleep(time.Millisecond)
		inVerdict.Add(-1)
		verdictCount.Add(1)
		return nil
	})

	pkt := udpPacket(server4, client4, response(t, "example.com. 60 IN A 203.0.113.2"), false)
	for id := uint32(1); id <= total; id++ {
		if ret := ic.handle(nfAttr(id, pkt)); ret != 0 {
			t.Fatalf("handle(%d) = %d, want 0", id, ret)
		}
	}
	ic.wg.Wait()
	_ = ic.Close()

	if got := maxHook.Load(); got > limit {
		t.Errorf("peak concurrent hooks = %d, want <= %d", got, limit)
	}
	if got := concurrentVerdicts.Load(); got != 0 {
		t.Errorf("verdictFn ran concurrently %d times, want 0", got)
	}
	if got := verdictCount.Load(); got != total {
		t.Errorf("verdictCount = %d, want %d", got, total)
	}
}

func TestInterceptorCloseUnblocksFullPoolAndSkipsLateVerdict(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var verdicts atomic.Int32

	ic := testInterceptor(1, func(_ net.Addr, _ *dns.Msg, _ string, _ bool) *dns.Msg {
		close(entered)
		<-release
		return nil
	}, func(_ uint32, _ []byte) error {
		verdicts.Add(1)
		return nil
	})

	pkt := udpPacket(server4, client4, response(t, "example.com. 60 IN A 203.0.113.3"), false)
	if ret := ic.handle(nfAttr(1, pkt)); ret != 0 {
		t.Fatalf("handle(1) = %d, want 0", ret)
	}
	<-entered

	secondRet := make(chan int, 1)
	go func() {
		secondRet <- ic.handle(nfAttr(2, pkt))
	}()
	time.Sleep(20 * time.Millisecond)

	var closeWG sync.WaitGroup
	closeWG.Add(1)
	go func() {
		defer closeWG.Done()
		_ = ic.Close()
	}()

	select {
	case ret := <-secondRet:
		if ret != 1 {
			t.Fatalf("second handle returned %d after Close, want 1", ret)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("blocked handle did not unblock on Close")
	}

	close(release)
	closeWG.Wait()
	if got := verdicts.Load(); got != 0 {
		t.Errorf("verdicts after Close = %d, want 0", got)
	}
}
