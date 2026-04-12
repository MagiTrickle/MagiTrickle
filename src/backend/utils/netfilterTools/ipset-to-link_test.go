package netfilterTools

import (
	"net"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func TestIsDefaultRoute(t *testing.T) {
	t.Run("nil destination is treated as default", func(t *testing.T) {
		if !isDefaultRoute(netlink.Route{}) {
			t.Fatal("expected route with nil destination to be default")
		}
	})

	t.Run("zero mask is treated as default", func(t *testing.T) {
		if !isDefaultRoute(netlink.Route{
			Dst: &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
		}) {
			t.Fatal("expected /0 route to be default")
		}
	})

	t.Run("specific subnet is not treated as default", func(t *testing.T) {
		if isDefaultRoute(netlink.Route{
			Dst: &net.IPNet{IP: net.IPv4(10, 0, 0, 0), Mask: net.CIDRMask(24, 32)},
		}) {
			t.Fatal("expected non-default subnet route")
		}
	})
}

func TestSelectDefaultRoute(t *testing.T) {
	routes := []netlink.Route{
		{
			Table:     unix.RT_TABLE_MAIN,
			LinkIndex: 6,
			Priority:  400,
			Dst:       &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
		},
		{
			Table:     unix.RT_TABLE_MAIN,
			LinkIndex: 3,
			Priority:  100,
			Dst:       &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
			Gw:        net.IPv4(192, 0, 2, 1),
		},
		{
			Table:     100,
			LinkIndex: 2,
			Priority:  1,
			Dst:       &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
		},
		{
			Table:     unix.RT_TABLE_MAIN,
			LinkIndex: 7,
			Priority:  10,
			Type:      unix.RTN_BLACKHOLE,
			Dst:       &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
		},
	}

	selected := selectDefaultRoute(routes)
	if selected == nil {
		t.Fatal("expected selected default route")
	}
	if selected.LinkIndex != 3 {
		t.Fatalf("expected route with lowest priority metric, got link index %d", selected.LinkIndex)
	}
}

func TestRouteLinkIndexAndGwUsesMultipathFallback(t *testing.T) {
	linkIndex, gw, ok := routeLinkIndexAndGw(netlink.Route{
		MultiPath: []*netlink.NexthopInfo{
			{LinkIndex: 9, Gw: net.IPv4(198, 51, 100, 1)},
		},
	})

	if !ok {
		t.Fatal("expected multipath route to resolve")
	}
	if linkIndex != 9 {
		t.Fatalf("expected link index 9, got %d", linkIndex)
	}
	if gw == nil || !gw.Equal(net.IPv4(198, 51, 100, 1)) {
		t.Fatalf("unexpected gateway: %v", gw)
	}
}
