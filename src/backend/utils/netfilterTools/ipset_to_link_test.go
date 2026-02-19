package netfilterTools

import (
	"errors"
	"testing"

	"github.com/vishvananda/netlink"
)

func TestGetUnusedMarkAndTableRequiresBothFree(t *testing.T) {
	origRuleList := ruleListFn
	origRouteList := routeListFilteredFn
	t.Cleanup(func() {
		ruleListFn = origRuleList
		routeListFilteredFn = origRouteList
	})

	ruleListFn = func(_ int) ([]netlink.Rule, error) {
		return []netlink.Rule{
			{Mark: 100, Table: 1000},
			{Mark: 101, Table: 1001},
		}, nil
	}
	routeListFilteredFn = func(_ int, _ *netlink.Route, _ uint64) ([]netlink.Route, error) {
		return []netlink.Route{
			{Table: 102},
		}, nil
	}

	link := &IPSetToLink{startIdx: 100}
	idx, err := link.getUnusedMarkAndTable()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if idx != 103 {
		t.Fatalf("expected idx=103, got idx=%d", idx)
	}
}

func TestGetUnusedMarkAndTableNoFree(t *testing.T) {
	origRuleList := ruleListFn
	origRouteList := routeListFilteredFn
	t.Cleanup(func() {
		ruleListFn = origRuleList
		routeListFilteredFn = origRouteList
	})

	ruleListFn = func(_ int) ([]netlink.Rule, error) {
		return nil, nil
	}
	routeListFilteredFn = func(_ int, _ *netlink.Route, _ uint64) ([]netlink.Route, error) {
		return nil, nil
	}

	link := &IPSetToLink{startIdx: 0x7ffffffe}
	_, err := link.getUnusedMarkAndTable()
	if !errors.Is(err, ErrNoFreeMarkTable) {
		t.Fatalf("expected ErrNoFreeMarkTable, got: %v", err)
	}
}
