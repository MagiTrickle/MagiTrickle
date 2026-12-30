//go:build testing

package routing

import (
	"errors"
	"net"
	"testing"

	"magitrickle/models"
	"magitrickle/rulesets"
	"magitrickle/utils/intID"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"
)

type foreignRoute struct{ Route }

type errRouter struct {
	prepare func([]netfilterTools.RouteSpec, map[string]bool) ([]Route, error)
	commit  func([]Route) error
}

func (r *errRouter) Prepare(specs []netfilterTools.RouteSpec, refill map[string]bool) ([]Route, error) {
	return r.prepare(specs, refill)
}
func (r *errRouter) Commit(routes []Route) error {
	if r.commit != nil {
		return r.commit(routes)
	}
	return nil
}

type failingRoute struct {
	failV4 error
	failV6 error
	onAdd  func()
}

func (r *failingRoute) AddIPv4Subnet(netfilterTools.IPv4Subnet, netfilterTools.IPSetTimeout) error {
	if r.onAdd != nil {
		r.onAdd()
	}
	return r.failV4
}
func (r *failingRoute) AddIPv6Subnet(netfilterTools.IPv6Subnet, netfilterTools.IPSetTimeout) error {
	if r.onAdd != nil {
		r.onAdd()
	}
	return r.failV6
}

func TestFromNetfilterAdapter(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	for _, tc := range [][2]string{{"filter", "FORWARD"}, {"mangle", "PREROUTING"}, {"nat", "POSTROUTING"}} {
		_ = ipt.RegisterChainPatch(tc[0], tc[1])
	}
	nh := &netfilterTools.Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt}
	nfRouter := nh.Router("ROUTING")
	adapter := FromNetfilter(nfRouter)

	// Disabled router -> Prepare returns nil routes + ErrRouterDisabled.
	if routes, err := adapter.Prepare([]netfilterTools.RouteSpec{{Name: "a", Interface: "wg0"}}, nil); routes != nil || err == nil {
		t.Fatalf("disabled Prepare = (%v, %v)", routes, err)
	}

	if err := nfRouter.Enable(); err != nil {
		t.Fatal(err)
	}
	defer nfRouter.Disable()

	// Empty Prepare + Commit succeeds.
	routes, err := adapter.Prepare(nil, nil)
	if err != nil || len(routes) != 0 {
		t.Fatalf("empty Prepare = (%v, %v)", routes, err)
	}
	if err := adapter.Commit(routes); err != nil {
		t.Fatalf("empty Commit = %v", err)
	}

	// Commit rejects non-*netfilterTools.Route implementation and passes *netfilterTools.Route through.
	if err := adapter.Commit([]Route{foreignRoute{}}); err == nil {
		t.Fatal("Commit accepted foreign Route type")
	}
	if err := adapter.Commit([]Route{&netfilterTools.Route{}}); err == nil {
		t.Fatal("Commit accepted unknown *netfilterTools.Route")
	}
}

func TestTableAndSyncEdgeCases(t *testing.T) {
	rc := recordsCache.New()
	rc.AddAddress("a.test", net.ParseIP("2001:db8::1").To16(), 60)
	rc.AddAddress("a.test", net.IPv4(1, 2, 3, 4).To4(), 60)

	id := intID.ID{0x11, 0x22, 0x33, 0x44}
	rs, ok := rulesets.FromGroup(&models.Group{
		ID:        id,
		Name:      "g",
		Interface: "wg0",
		Enable:    true,
		Rules: []*models.Rule{
			{ID: intID.ID{1}, Type: models.RuleTypeDomain, Rule: "a.test", Enable: true},
			{ID: intID.ID{2}, Type: models.RuleTypeSubnet, Rule: "10.0.0.0/8", Enable: true},
		},
	})
	if !ok {
		t.Fatal("FromGroup returned false")
	}

	// 1. Prepare returns mismatched route slice length.
	tbl := New(&errRouter{
		prepare: func([]netfilterTools.RouteSpec, map[string]bool) ([]Route, error) { return []Route{}, nil },
	}, rc)
	if err := tbl.Apply([]rulesets.RuleSet{rs}); err == nil {
		t.Fatal("expected length mismatch ApplyError")
	}

	// 2. Prepare returns nil route without RouteError + single non-RouteError in splitRouteErrors.
	tbl2 := New(&errRouter{
		prepare: func([]netfilterTools.RouteSpec, map[string]bool) ([]Route, error) {
			return []Route{nil}, errors.New("generic router warning")
		},
	}, rc)
	var applyErr *ApplyError
	if err := tbl2.Apply([]rulesets.RuleSet{rs}); !errors.As(err, &applyErr) || applyErr.Fatal == nil || len(applyErr.RuleSets) != 1 {
		t.Fatalf("nil route ApplyError = %v", err)
	}

	// 3. Brand-new route fill error marks unsynced and exercises IPv6 subnets.addAddress + replayJournal addAddress error.
	fr := &failingRoute{failV4: errors.New("v4 full"), failV6: errors.New("v6 full")}
	tbl3 := New(&errRouter{
		prepare: func([]netfilterTools.RouteSpec, map[string]bool) ([]Route, error) { return []Route{fr}, nil },
	}, rc)
	fr.onAdd = func() {
		// Record an address into the active journal while fill is running (exercises journal + replayJournal addAddress error).
		tbl3.journal(fr, Address{IP: []byte{1, 2}, TTL: 60})                      // invalid len -> ignored in journal
		tbl3.journal(fr, Address{IP: net.IPv4(9, 9, 9, 9).To4(), TTL: 60})       // replayed and fails in replayJournal
		fr.onAdd = nil
	}
	if err := tbl3.Apply([]rulesets.RuleSet{rs}); err == nil {
		t.Fatal("expected fill failure ApplyError")
	}
	if !tbl3.unsynced[rs.Key()] {
		t.Error("brand-new route with fill error was not marked unsynced")
	}

	// 4. AddAddresses with bad IP length (single-route path hits addAddress unexpected length + log error)
	// and matching() hitting containsReal on Address.Real.
	tbl3.AddAddresses([]string{"a.test"}, []Address{{IP: []byte{1, 2}, TTL: 60}})
	matched := matching(rs, []string{"other.test"}, []Address{
		{IP: net.IPv4(198, 18, 0, 1).To4(), Real: net.IPv4(10, 1, 2, 3).To4(), TTL: 60},
	})
	if len(matched) != 1 {
		t.Fatalf("matching via Real subnet = %v, want 1", matched)
	}
}
