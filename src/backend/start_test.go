package magitrickle

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
)

func TestRetryLoopMergesBurstOfRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	requests := make(chan struct{}, 1)
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		retryLoop(ctx, requests, time.Hour, 50*time.Millisecond, func() { calls.Add(1) })
	}()

	// Пачка запросов, как при переподключении интерфейса.
	for range 20 {
		select {
		case requests <- struct{}{}:
		default:
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Errorf("burst of requests caused %d retries, want 1", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retry loop did not stop after cancel")
	}
}

func TestRetryLoopStopsDuringDebounce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	requests := make(chan struct{}, 1)
	requests <- struct{}{}
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		retryLoop(ctx, requests, time.Hour, time.Hour, func() { calls.Add(1) })
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retry loop did not stop while waiting")
	}
	if calls.Load() != 0 {
		t.Error("retry ran after cancel")
	}
}

func TestInterfaceEventsKeepLatestPerInterface(t *testing.T) {
	events := newInterfaceEvents()
	for i := range 5 {
		events.putAddr("wg0", netlink.AddrUpdate{LinkIndex: i})
	}
	events.putAddr("wg1", netlink.AddrUpdate{LinkIndex: 100})

	select {
	case <-events.ready:
	default:
		t.Fatal("no signal after events were queued")
	}
	links, addrs := events.take()
	if len(links) != 0 || len(addrs) != 2 || addrs["wg0"].LinkIndex != 4 {
		t.Errorf("take() = %v %v, want the latest event of each interface", links, addrs)
	}
	if _, addrs := events.take(); len(addrs) != 0 {
		t.Error("events were not cleared by take")
	}
}

func TestWatchUpdatesResubscribesAfterClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	first, firstDone := make(chan int, 1), make(chan struct{})
	second, secondDone := make(chan int, 1), make(chan struct{})
	first <- 1
	second <- 2
	close(first)

	handled := make(chan int, 10)
	resubscribed := make(chan struct{}, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		watchUpdates(ctx, first, firstDone,
			func() (chan int, chan struct{}, error) { return second, secondDone, nil },
			func(event int) { handled <- event },
			func() { resubscribed <- struct{}{} })
	}()

	for _, want := range []int{1, 2} {
		select {
		case got := <-handled:
			if got != want {
				t.Fatalf("event = %d, want %d", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("event %d was not handled", want)
		}
	}
	select {
	case <-resubscribed:
	default:
		t.Error("resubscribed was not called, lost events would go unnoticed")
	}
	cancel()
	for name, ch := range map[string]chan struct{}{"first subscription": firstDone, "second subscription": secondDone, "watcher": stopped} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Errorf("%s was not closed", name)
		}
	}
}
