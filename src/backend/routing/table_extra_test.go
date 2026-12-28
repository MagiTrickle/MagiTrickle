package routing

import (
	"errors"
	"net"
	"strings"
	"testing"

	"magitrickle/models"
	"magitrickle/rulesets"
	"magitrickle/utils/intID"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/rs/zerolog"
)

type mockBatchRoute struct {
	v4Entries []netfilterTools.IPv4Entry
	v6Entries []netfilterTools.IPv6Entry
	v4Err     error
	v6Err     error
}

func (r *mockBatchRoute) AddIPv4Subnet(netfilterTools.IPv4Subnet, netfilterTools.IPSetTimeout) error {
	return r.v4Err
}
func (r *mockBatchRoute) AddIPv6Subnet(netfilterTools.IPv6Subnet, netfilterTools.IPSetTimeout) error {
	return r.v6Err
}
func (r *mockBatchRoute) AddIPv4Batch(entries []netfilterTools.IPv4Entry) error {
	if r.v4Err != nil {
		return r.v4Err
	}
	r.v4Entries = append(r.v4Entries, entries...)
	return nil
}
func (r *mockBatchRoute) AddIPv6Batch(entries []netfilterTools.IPv6Entry) error {
	if r.v6Err != nil {
		return r.v6Err
	}
	r.v6Entries = append(r.v6Entries, entries...)
	return nil
}
func (r *mockBatchRoute) AddIPv4Subnets(want map[netfilterTools.IPv4Subnet]netfilterTools.IPSetTimeout) error {
	for s, ttl := range want {
		var t uint32
		if ttl != nil {
			t = *ttl
		}
		r.v4Entries = append(r.v4Entries, netfilterTools.IPv4Entry{Subnet: s, Timeout: t})
	}
	return r.v4Err
}
func (r *mockBatchRoute) AddIPv6Subnets(want map[netfilterTools.IPv6Subnet]netfilterTools.IPSetTimeout) error {
	for s, ttl := range want {
		var t uint32
		if ttl != nil {
			t = *ttl
		}
		r.v6Entries = append(r.v6Entries, netfilterTools.IPv6Entry{Subnet: s, Timeout: t})
	}
	return r.v6Err
}

type batchTestRouter struct {
	route *mockBatchRoute
}

func (r *batchTestRouter) Prepare(specs []netfilterTools.RouteSpec, _ map[string]bool) ([]Route, error) {
	out := make([]Route, len(specs))
	for i := range specs {
		out[i] = r.route
	}
	return out, nil
}
func (r *batchTestRouter) Commit([]Route) error { return nil }

func TestRoutingBatchSubnetsAndEdgeCases(t *testing.T) {
	oldLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(oldLevel) })

	br := &mockBatchRoute{}
	tbl := New(&batchTestRouter{route: br}, recordsCache.New())

	// Build ruleset with domain, 0.0.0.0/0, ::/0, and permanent host 1.1.1.1/32.
	rs, _ := rulesets.FromGroup(&models.Group{
		ID:        intID.ID{1, 2, 3, 4},
		Name:      "G",
		Interface: "wg0",
		Enable:    true,
		Priority:  models.DefaultGroupPriority,
		Rules: []*models.Rule{
			{ID: intID.ID{1}, Type: models.RuleTypeDomain, Rule: "example.com", Enable: true},
			{ID: intID.ID{2}, Type: models.RuleTypeSubnet, Rule: "0.0.0.0/0", Enable: true},
			{ID: intID.ID{3}, Type: models.RuleTypeSubnet6, Rule: "::/0", Enable: true},
			{ID: intID.ID{4}, Type: models.RuleTypeSubnet, Rule: "1.1.1.1/32", Enable: true},
		},
	})
	if err := tbl.Apply([]rulesets.RuleSet{rs}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !tbl.HasSubnets() {
		t.Fatal("HasSubnets() = false")
	}
	// 0.0.0.0/0 splits into 2 /1 halves + 1.1.1.1 host = 3 IPv4 entries; ::/0 splits into 2 /1 halves = 2 IPv6 entries.
	if len(br.v4Entries) != 3 || len(br.v6Entries) != 2 {
		t.Fatalf("batch fill = (%d v4, %d v6), want (3, 2)", len(br.v4Entries), len(br.v6Entries))
	}

	// AddAddresses with >1 addresses uses entryBatchRoute (skips permanent 1.1.1.1, adds v4, v6, logs bad IP len).
	br.v4Entries, br.v6Entries = nil, nil
	matches := tbl.AddAddresses([]string{"example.com"}, []Address{
		{IP: net.IPv4(1, 1, 1, 1).To4(), TTL: 60}, // permanent host -> skipped
		{IP: net.IPv4(2, 2, 2, 2).To4(), TTL: 60},
		{IP: net.ParseIP("2001:db8::1"), TTL: 60},
		{IP: net.IP{9, 9}, TTL: 60}, // invalid len -> logged
	})
	if len(matches) != 1 || len(br.v4Entries) != 1 || len(br.v6Entries) != 1 {
		t.Fatalf("batch AddAddresses = (matches=%d, v4=%d, v6=%d)", len(matches), len(br.v4Entries), len(br.v6Entries))
	}

	// Batch error paths logged without panicking.
	br.v4Err = errors.New("v4 batch fail")
	br.v6Err = errors.New("v6 batch fail")
	tbl.AddAddresses([]string{"example.com"}, []Address{
		{IP: net.IPv4(3, 3, 3, 3).To4(), TTL: 60},
		{IP: net.ParseIP("2001:db8::2"), TTL: 60},
	})

	// Empty AddAddresses / Match return nil.
	if got := tbl.AddAddresses(nil, nil); got != nil {
		t.Errorf("AddAddresses(nil) = %v", got)
	}
	if got := tbl.Match(nil, nil); got != nil {
		t.Errorf("Match(nil) = %v", got)
	}

	// ApplyError.Error() joins fatal and sorted ruleset errors.
	ae := &ApplyError{
		Fatal:    errors.New("fatal"),
		RuleSets: map[string]error{"b": errors.New("errB"), "a": errors.New("errA")},
	}
	if s := ae.Error(); !strings.Contains(s, "fatal") || !strings.Contains(s, "errA") || !strings.Contains(s, "errB") {
		t.Errorf("ApplyError.Error() = %q", s)
	}

	// FromNetfilter adapter: Commit rejects non-*netfilterTools.Route; Prepare returns nil when disabled.
	nfRouter := (&netfilterTools.Helper{ChainPrefix: "MT_"}).Router("R")
	adapter := FromNetfilter(nfRouter)
	if routes, err := adapter.Prepare(nil, nil); routes != nil || !errors.Is(err, netfilterTools.ErrRouterDisabled) {
		t.Fatalf("disabled adapter.Prepare = (%v, %v)", routes, err)
	}
	if err := adapter.Commit([]Route{br}); err == nil {
		t.Fatal("adapter.Commit accepted foreign Route")
	}

	// write() aggregates multiple per-subnet errors.
	err := write(map[netfilterTools.IPv4Subnet]netfilterTools.IPSetTimeout{
		{Address: [4]byte{1, 1, 1, 1}}: nil,
		{Address: [4]byte{2, 2, 2, 2}}: nil,
	}, func(netfilterTools.IPv4Subnet, netfilterTools.IPSetTimeout) error {
		return errors.New("nope")
	})
	if err == nil || !strings.Contains(err.Error(), "and 1 more") {
		t.Fatalf("write multi-error = %v", err)
	}

	// HasSubnets false when no subnet rules.
	noSub := New(&batchTestRouter{route: &mockBatchRoute{}}, recordsCache.New())
	if noSub.HasSubnets() {
		t.Error("empty table HasSubnets() = true")
	}
}
