package fakeIP

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"magitrickle/utils/netfilterTools"
)

type runTestNAT struct {
	setCalled chan struct{}
	setErr    error
}

func (n *runTestNAT) Add([]netfilterTools.NATMapping) error { return nil }
func (n *runTestNAT) Set([]netfilterTools.NATMapping) error {
	select {
	case n.setCalled <- struct{}{}:
	default:
	}
	return n.setErr
}

func TestPoolRunSupportsContainsAndMultiPrefixWrap(t *testing.T) {
	p1 := netip.MustParsePrefix("198.19.0.0/31")
	p2 := netip.MustParsePrefix("198.19.1.0/31")
	p6 := netip.MustParsePrefix("2001:2::/127")
	nat := &runTestNAT{setCalled: make(chan struct{}, 1)}

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := New([]netip.Prefix{p1, p2, p6}, nat)
	p.now = func() time.Time { return now }

	if !p.Supports(netip.MustParseAddr("1.1.1.1")) || !p.Supports(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("Supports failed for configured families")
	}
	if !p.Contains(netip.MustParseAddr("198.19.0.1")) || !p.Contains(netip.MustParseAddr("2001:2::1")) || p.Contains(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("Contains mismatch")
	}

	// Allocate across both IPv4 /31 prefixes (4 addresses total) to exercise prefix wrap in next().
	reals := []netip.Addr{
		netip.MustParseAddr("1.1.1.1"),
		netip.MustParseAddr("1.1.1.2"),
		netip.MustParseAddr("1.1.1.3"),
		netip.MustParseAddr("1.1.1.4"),
	}
	fakes, err := p.Assign("multi.test", reals, time.Second)
	if err != nil || len(fakes) != 4 {
		t.Fatalf("Assign across 2 prefixes = (%v, %v)", fakes, err)
	}
	// next() on an addr outside prefixes returns it unchanged.
	outside := netip.MustParseAddr("8.8.8.8")
	if p.next(outside) != outside {
		t.Error("next(outside) changed address")
	}
	// release() with nothing expired is a no-op.
	if err := p.release(); err != nil {
		t.Fatalf("release with no expired leases: %v", err)
	}

	// Advance past ttl + releaseGrace and run Pool.Run to verify background release and ctx cancellation.
	now = now.Add(time.Second + releaseGrace + time.Second)
	nat.setErr = errors.New("transient error")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx, 2*time.Millisecond)
	}()
	select {
	case <-nat.setCalled:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Pool.Run did not trigger release")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Pool.Run did not stop on cancel")
	}
}
