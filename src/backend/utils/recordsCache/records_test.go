package recordsCache

import (
	"bytes"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLoop(t *testing.T) {
	r := New()
	r.AddAlias("1", "2", 60)
	r.AddAlias("2", "1", 60)
	if r.GetAddresses("1") != nil {
		t.Fatal("loop detected")
	}
	if r.GetAddresses("2") != nil {
		t.Fatal("loop detected")
	}
}

func TestCName(t *testing.T) {
	r := New()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 60)
	r.AddAlias("gateway.example.com", "example.com", 60)
	records := r.GetAddresses("gateway.example.com")
	if records == nil {
		t.Fatal("no records")
	}
	if bytes.Compare(records[0].Address, []byte{1, 2, 3, 4}) != 0 {
		t.Fatal("cname mismatch")
	}
}

func TestA(t *testing.T) {
	r := New()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 60)
	records := r.GetAddresses("example.com")
	if records == nil {
		t.Fatal("no records")
	}
	if bytes.Compare(records[0].Address, []byte{1, 2, 3, 4}) != 0 {
		t.Fatal("cname mismatch")
	}
}

func newWithClock() (*Records, func(time.Duration)) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := New()
	r.nowFn = func() time.Time { return now }
	return r, func(d time.Duration) { now = now.Add(d) }
}

func TestDeprecated(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 0)
	advance(time.Nanosecond)
	records := r.GetAddresses("example.com")
	if records != nil {
		t.Fatal("deprecated records")
	}
}

func TestNotExistedA(t *testing.T) {
	r := New()
	records := r.GetAddresses("example.com")
	if records != nil {
		t.Fatal("not existed records")
	}
}

func TestNotExistedCNameAlias(t *testing.T) {
	r := New()
	r.AddAlias("gateway.example.com", "example.com", 60)
	records := r.GetAddresses("gateway.example.com")
	if records != nil {
		t.Fatal("not existed records")
	}
}

func TestReplacing(t *testing.T) {
	r := New()
	r.AddAlias("gateway.example.com", "example.com", 60)
	r.AddAddress("gateway.example.com", []byte{1, 2, 3, 4}, 60)
	records := r.GetAddresses("gateway.example.com")
	if bytes.Compare(records[0].Address, []byte{1, 2, 3, 4}) != 0 {
		t.Fatal("mismatch")
	}
}

func TestAliases(t *testing.T) {
	r := New()
	r.AddAddress("1", []byte{1, 2, 3, 4}, 60)
	r.AddAlias("2", "1", 60)
	r.AddAlias("3", "2", 60)
	r.AddAlias("4", "2", 60)
	r.AddAlias("5", "1", 60)
	aliases := r.GetAliases("1")
	if aliases == nil {
		t.Fatal("no aliases")
	}
	if !slices.Contains(aliases, "1") {
		t.Fatal("no 1")
	}
	if !slices.Contains(aliases, "2") {
		t.Fatal("no 2")
	}
	if !slices.Contains(aliases, "3") {
		t.Fatal("no 3")
	}
	if !slices.Contains(aliases, "4") {
		t.Fatal("no 4")
	}
	if !slices.Contains(aliases, "5") {
		t.Fatal("no 5")
	}
}

func TestMultipleAddresses(t *testing.T) {
	r := New()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 60)
	r.AddAddress("example.com", []byte{5, 6, 7, 8}, 60)
	r.AddAddress("example.com", []byte{9, 10, 11, 12}, 60)

	records := r.GetAddresses("example.com")
	if len(records) != 3 {
		t.Fatalf("expected 3 addresses, got %d", len(records))
	}
}

func TestAddressDeadlineUpdate(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 1)
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 60) // same IP, longer TTL

	records := r.GetAddresses("example.com")
	if len(records) != 1 {
		t.Fatalf("expected 1 address, got %d", len(records))
	}

	advance(2 * time.Second)
	records = r.GetAddresses("example.com")
	if records == nil {
		t.Fatal("address should still be valid after TTL update")
	}
}

func TestAliasUpdate(t *testing.T) {
	r := New()
	r.AddAddress("target1", []byte{1, 1, 1, 1}, 60)
	r.AddAddress("target2", []byte{2, 2, 2, 2}, 60)

	r.AddAlias("alias", "target1", 60)
	records := r.GetAddresses("alias")
	if !bytes.Equal(records[0].Address, []byte{1, 1, 1, 1}) {
		t.Fatal("should resolve to target1")
	}

	// Update alias to point to target2
	r.AddAlias("alias", "target2", 60)
	records = r.GetAddresses("alias")
	if !bytes.Equal(records[0].Address, []byte{2, 2, 2, 2}) {
		t.Fatal("should resolve to target2 after update")
	}

	// Verify reverse index updated correctly
	aliases1 := r.GetAliases("target1")
	if slices.Contains(aliases1, "alias") {
		t.Fatal("alias should not point to target1 anymore")
	}

	aliases2 := r.GetAliases("target2")
	if !slices.Contains(aliases2, "alias") {
		t.Fatal("alias should point to target2")
	}
}

func TestAliasesWithExpiredAddress(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("1", []byte{1, 2, 3, 4}, 0)
	r.AddAlias("2", "1", 60)

	advance(time.Second)
	r.cleanupRecords()

	aliases := r.GetAliases("1")
	if aliases == nil {
		t.Fatal("no aliases")
	}
	records := r.GetAddresses("2")
	if records != nil {
		t.Fatal("no addresses should be here")
	}
}

func TestExpiredAliasInChain(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("target", []byte{1, 2, 3, 4}, 60)
	r.AddAlias("middle", "target", 0) // expires immediately
	r.AddAlias("start", "middle", 60)

	advance(time.Second)

	records := r.GetAddresses("start")
	if records != nil {
		t.Fatal("should not resolve through expired alias")
	}
}

func TestDeepCNameChain(t *testing.T) {
	r := New()
	r.AddAddress("level5", []byte{5, 5, 5, 5}, 60)
	r.AddAlias("level4", "level5", 60)
	r.AddAlias("level3", "level4", 60)
	r.AddAlias("level2", "level3", 60)
	r.AddAlias("level1", "level2", 60)

	records := r.GetAddresses("level1")
	if records == nil {
		t.Fatal("should resolve deep chain")
	}
	if !bytes.Equal(records[0].Address, []byte{5, 5, 5, 5}) {
		t.Fatal("wrong address from deep chain")
	}
}

func TestListKnownDomains(t *testing.T) {
	r := New()
	r.AddAddress("domain1.com", []byte{1, 1, 1, 1}, 60)
	r.AddAddress("domain2.com", []byte{2, 2, 2, 2}, 60)
	r.AddAlias("alias1.com", "domain1.com", 60)
	r.AddAlias("alias2.com", "domain2.com", 60)

	domains := r.ListKnownDomains()
	if len(domains) != 4 {
		t.Fatalf("expected 4 domains, got %d", len(domains))
	}

	expected := []string{"domain1.com", "domain2.com", "alias1.com", "alias2.com"}
	for _, e := range expected {
		if !slices.Contains(domains, e) {
			t.Fatalf("missing domain: %s", e)
		}
	}
}

func TestSelfAlias(t *testing.T) {
	r := New()
	r.AddAddress("example.com", []byte{1, 2, 3, 4}, 60)
	r.AddAlias("example.com", "example.com", 60) // self-reference should be ignored

	records := r.GetAddresses("example.com")
	if records == nil {
		t.Fatal("self-alias should not break resolution")
	}
	if !bytes.Equal(records[0].Address, []byte{1, 2, 3, 4}) {
		t.Fatal("wrong address")
	}
}

func TestPartialExpiredAddresses(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("example.com", []byte{1, 1, 1, 1}, 0)  // expires immediately
	r.AddAddress("example.com", []byte{2, 2, 2, 2}, 60) // valid

	advance(time.Second)

	records := r.GetAddresses("example.com")
	if len(records) != 1 {
		t.Fatalf("expected 1 valid address, got %d", len(records))
	}
	if !bytes.Equal(records[0].Address, []byte{2, 2, 2, 2}) {
		t.Fatal("wrong address returned")
	}
}

func TestCleanup(t *testing.T) {
	r, advance := newWithClock()
	r.AddAddress("expired.com", []byte{1, 1, 1, 1}, 0)
	r.AddAddress("valid.com", []byte{2, 2, 2, 2}, 60)
	r.AddAlias("expired-alias.com", "valid.com", 0)
	r.AddAlias("valid-alias.com", "valid.com", 60)
	r.AddAlias("valid-expired-alias.com", "expired.com", 60)

	advance(time.Second)
	r.cleanupRecords()

	domains := r.ListKnownDomains()
	if slices.Contains(domains, "expired.com") {
		t.Fatal("expired address should be cleaned up")
	}
	if slices.Contains(domains, "expired-alias.com") {
		t.Fatal("expired alias should be cleaned up")
	}
	if !slices.Contains(domains, "valid.com") {
		t.Fatal("valid address should remain")
	}
	if !slices.Contains(domains, "valid-alias.com") {
		t.Fatal("valid alias should remain")
	}
	if !slices.Contains(domains, "valid-expired-alias.com") {
		t.Fatal("valid alias should remain")
	}
}

func TestGetAliasesNoReverse(t *testing.T) {
	r := New()
	r.AddAddress("standalone.com", []byte{1, 2, 3, 4}, 60)

	aliases := r.GetAliases("standalone.com")
	if len(aliases) != 1 {
		t.Fatalf("expected 1 alias (itself), got %d", len(aliases))
	}
	if aliases[0] != "standalone.com" {
		t.Fatal("should contain itself")
	}
}

func TestGetAliasesUnknownDomain(t *testing.T) {
	r := New()
	aliases := r.GetAliases("unknown.com")
	if len(aliases) != 1 || aliases[0] != "unknown.com" {
		t.Fatal("unknown domain should return only itself")
	}
}

func TestGetAddressesResultIsNotChangedByLaterUpdates(t *testing.T) {
	r := New()
	ip := net.IPv4(1, 1, 1, 1).To4()
	r.AddAddress("example.com", ip, 60)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			r.AddAddress("example.com", ip, 120)
		}
	}()
	for range 100 {
		for _, address := range r.GetAddresses("example.com") {
			_ = address.Deadline
		}
	}
	<-done
}

func TestCaseInsensitiveDomains(t *testing.T) {
	r := New()
	r.AddAddress("Cdn.Example.COM", []byte{1, 2, 3, 4}, 60)
	r.AddAlias("Ya.Ru", "cdn.example.com", 60)
	r.AddAlias("YA.ru", "ya.ru", 60) // self-alias in different case must be ignored

	if got := r.GetAddresses("ya.ru"); len(got) != 1 || !bytes.Equal(got[0].Address, []byte{1, 2, 3, 4}) {
		t.Fatalf("GetAddresses(ya.ru) = %v, want 1.2.3.4", got)
	}
	aliases := r.GetAliases("CDN.EXAMPLE.COM")
	if !slices.Contains(aliases, "cdn.example.com") || !slices.Contains(aliases, "ya.ru") {
		t.Fatalf("GetAliases(CDN.EXAMPLE.COM) = %v, want cdn.example.com and ya.ru", aliases)
	}
	if len(r.ListKnownDomains()) != 2 {
		t.Fatalf("ListKnownDomains() = %v, want 2 canonical domains", r.ListKnownDomains())
	}
}

func TestGetTargetsFastAndCyclePaths(t *testing.T) {
	r := New()
	r.AddAddress("direct.com", []byte{1, 1, 1, 1}, 60)
	if got := r.GetTargets("direct.com"); got != nil {
		t.Fatalf("GetTargets(direct.com) = %v, want nil", got)
	}

	r.AddAddress("onehop.com", []byte{1, 1, 1, 2}, 60)
	r.AddAlias("onehop.com", "cdn.net", 60)
	if got := r.GetTargets("onehop.com"); !slices.Equal(got, []string{"cdn.net"}) {
		t.Fatalf("GetTargets(onehop.com) = %v, want [cdn.net]", got)
	}

	r.AddAddress("chain.com", []byte{1, 1, 1, 3}, 60)
	r.AddAlias("chain.com", "mid.net", 60)
	r.AddAlias("mid.net", "leaf.net", 60)
	if got := r.GetTargets("chain.com"); !slices.Equal(got, []string{"mid.net", "leaf.net"}) {
		t.Fatalf("GetTargets(chain.com) = %v, want [mid.net leaf.net]", got)
	}

	r.AddAddress("loop1.com", []byte{1, 1, 1, 4}, 60)
	r.AddAlias("loop1.com", "loop2.com", 60)
	r.AddAlias("loop2.com", "loop1.com", 60)
	if got := r.GetTargets("loop1.com"); !slices.Equal(got, []string{"loop2.com"}) {
		t.Fatalf("GetTargets(loop1.com) = %v, want [loop2.com]", got)
	}
}

func TestSaveLoadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dns-cache.gob")

	src := New()
	src.AddAddress("example.com", net.IPv4(93, 184, 216, 34).To4(), 120)
	src.AddAlias("www.example.com", "example.com", 120)
	// Expired and FakeIP entries must not be persisted.
	src.AddAddress("expired.com", net.IPv4(1, 2, 3, 4).To4(), 0)
	src.AddFakeAddress("fake.com", net.IPv4(198, 19, 0, 1).To4(), net.IPv4(93, 184, 216, 34).To4(), 120)

	if err := src.SaveFile(path); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}

	dst := New()
	n, err := dst.LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if n != 2 {
		t.Fatalf("loaded %d records, want 2 (1 A + 1 CNAME)", n)
	}
	if addrs := dst.GetAddresses("www.example.com"); len(addrs) != 1 || !addrs[0].Address.Equal(net.IPv4(93, 184, 216, 34)) {
		t.Fatalf("www.example.com addrs = %v, want [93.184.216.34]", addrs)
	}
	if aliases := dst.GetAliases("example.com"); !slices.Contains(aliases, "www.example.com") {
		t.Fatalf("reverse aliases for example.com = %v, want www.example.com", aliases)
	}
	if got := dst.GetAddresses("expired.com"); got != nil {
		t.Errorf("expired.com was restored: %v", got)
	}
	if got := dst.GetAddresses("fake.com"); got != nil {
		t.Errorf("fake.com (FakeIP) was restored: %v", got)
	}
}
