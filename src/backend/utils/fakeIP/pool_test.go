package fakeIP

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"magitrickle/utils/netfilterTools"
)

// fakeNAT хранит действующие трансляции, как их видело бы ядро.
type fakeNAT struct {
	mu    sync.Mutex
	rules map[netip.Addr]netip.Addr
	adds  int
	err   error
	delay time.Duration
}

func (n *fakeNAT) Add(mappings []netfilterTools.NATMapping) error {
	time.Sleep(n.delay)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.adds++
	if n.err != nil {
		return n.err
	}
	for _, m := range mappings {
		if _, ok := n.rules[m.Fake]; ok {
			return fmt.Errorf("%s is already translated", m.Fake)
		}
		n.rules[m.Fake] = m.Real
	}
	return nil
}

func (n *fakeNAT) Set(mappings []netfilterTools.NATMapping) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return n.err
	}
	n.rules = make(map[netip.Addr]netip.Addr)
	for _, m := range mappings {
		n.rules[m.Fake] = m.Real
	}
	return nil
}

func newPool(prefixes ...string) (*Pool, *fakeNAT, *time.Time) {
	nat := &fakeNAT{rules: make(map[netip.Addr]netip.Addr)}
	var list []netip.Prefix
	for _, prefix := range prefixes {
		list = append(list, netip.MustParsePrefix(prefix))
	}
	p := New(list, nat)
	now := time.Now()
	p.now = func() time.Time { return now }
	return p, nat, &now
}

func assign(t *testing.T, p *Pool, name, real string) netip.Addr {
	t.Helper()
	fakes, err := p.Assign(name, []netip.Addr{netip.MustParseAddr(real)}, time.Minute)
	if err != nil {
		t.Fatalf("Assign(%s, %s): %v", name, real, err)
	}
	return fakes[0]
}

func TestSameRealAddressDiffersByDomain(t *testing.T) {
	p, nat, _ := newPool("198.19.0.0/16", "fd00::/112")
	google, youtube := assign(t, p, "google.com", "192.0.2.1"), assign(t, p, "youtube.com", "192.0.2.1")
	if google == youtube {
		t.Fatalf("both domains got %s", google)
	}
	for _, fake := range []netip.Addr{google, youtube} {
		if !p.Contains(fake) || nat.rules[fake] != netip.MustParseAddr("192.0.2.1") {
			t.Errorf("%s is translated to %s", fake, nat.rules[fake])
		}
	}
	if again := assign(t, p, "google.com", "192.0.2.1"); again != google {
		t.Errorf("repeated answer changed the address: %s, was %s", again, google)
	}
	if v6 := assign(t, p, "google.com", "2001:db8::1"); !v6.Is6() || !p.Contains(v6) {
		t.Errorf("IPv6 address got %s", v6)
	}
}

func TestExhaustedPool(t *testing.T) {
	p, _, now := newPool("10.0.0.0/31", "10.0.1.0/31")
	seen := make(map[netip.Addr]bool)
	for i := range 4 {
		seen[assign(t, p, fmt.Sprintf("d%d", i), "192.0.2.1")] = true
	}
	if len(seen) != 4 {
		t.Fatalf("addresses repeat: %v", seen)
	}
	fakes, err := p.Assign("d4", []netip.Addr{netip.MustParseAddr("192.0.2.1")}, time.Minute)
	if !errors.Is(err, ErrExhausted) || fakes[0].IsValid() {
		t.Fatalf("got %v, %v", fakes, err)
	}
	if _, err := p.Assign("d4", []netip.Addr{netip.MustParseAddr("2001:db8::1")}, time.Minute); err == nil {
		t.Error("IPv6 assigned from an IPv4 pool")
	}

	*now = now.Add(time.Minute + releaseGrace + time.Second)
	if err := p.release(); err != nil {
		t.Fatal(err)
	}
	assign(t, p, "d4", "192.0.2.1")
}

func TestReleaseKeepsRefreshedAddresses(t *testing.T) {
	p, nat, now := newPool("198.19.0.0/16")
	old, kept := assign(t, p, "old", "192.0.2.1"), assign(t, p, "kept", "192.0.2.1")
	*now = now.Add(time.Minute + releaseGrace)
	assign(t, p, "kept", "192.0.2.1")
	*now = now.Add(time.Second)
	if err := p.release(); err != nil {
		t.Fatal(err)
	}
	if _, ok := nat.rules[old]; ok || len(nat.rules) != 1 {
		t.Errorf("rules after release: %v", nat.rules)
	}
	if _, ok := nat.rules[kept]; !ok {
		t.Error("refreshed translation removed")
	}
}

// Адрес, трансляция которого не снята, не должен достаться другому домену.
func TestFailedReleaseKeepsAddressReserved(t *testing.T) {
	p, nat, now := newPool("10.0.0.0/32")
	assign(t, p, "old", "192.0.2.1")
	*now = now.Add(time.Hour)
	nat.err = errors.New("busy")
	if err := p.release(); err == nil {
		t.Fatal("release must fail")
	}
	nat.err = nil
	if _, err := p.Assign("new", []netip.Addr{netip.MustParseAddr("192.0.2.2")}, time.Minute); !errors.Is(err, ErrExhausted) {
		t.Fatalf("address with a live translation was reused: %v", err)
	}
	if err := p.release(); err != nil {
		t.Fatal(err)
	}
	if fake := assign(t, p, "new", "192.0.2.2"); nat.rules[fake] != netip.MustParseAddr("192.0.2.2") {
		t.Errorf("rules: %v", nat.rules)
	}
}

func TestFailedInstallIsRetried(t *testing.T) {
	p, nat, _ := newPool("198.19.0.0/16")
	nat.err = errors.New("busy")
	fakes, err := p.Assign("a", []netip.Addr{netip.MustParseAddr("192.0.2.1")}, time.Minute)
	if err == nil || fakes[0].IsValid() {
		t.Fatalf("got %v, %v without a translation", fakes, err)
	}
	nat.err = nil
	if fake := assign(t, p, "a", "192.0.2.1"); !nat.rules[fake].IsValid() {
		t.Error("not translated after the retry")
	}
}

func TestConcurrentAssignsShareCommits(t *testing.T) {
	p, nat, _ := newPool("198.19.0.0/16")
	nat.delay = 20 * time.Millisecond
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Каждый домен запрашивают двое: второй должен дождаться чужой трансляции.
			fakes, err := p.Assign(fmt.Sprintf("d%d", i/2), []netip.Addr{netip.MustParseAddr("192.0.2.1")}, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			nat.mu.Lock()
			defer nat.mu.Unlock()
			if !nat.rules[fakes[0]].IsValid() {
				t.Errorf("%s returned before its translation is in place", fakes[0])
			}
		}()
	}
	wg.Wait()
	if len(nat.rules) != 25 {
		t.Errorf("%d translations, want 25", len(nat.rules))
	}
	if nat.adds > 10 {
		t.Errorf("%d commits for 50 concurrent answers", nat.adds)
	}
}
