package netfilterTools

import (
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
	"net"
	"reflect"
	"testing"
)

func TestRouteCandidates(t *testing.T) {
	nh := &Helper{}
	nh.SetInterfacePriorities([]string{"wg0", "nwg0", "eth0"})
	for _, tc := range []struct {
		primary string
		want    []string
	}{
		{"wg0", []string{"wg0", "nwg0", "eth0"}}, {"nwg0", []string{"nwg0", "eth0"}},
		{"other0", []string{"other0"}}, {Blackhole, nil},
	} {
		if got := nh.routeCandidates(tc.primary); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v", tc.primary, got)
		}
	}
	nh.SetInterfacePriorities(nil)
	if got := nh.routeCandidates("wg0"); !reflect.DeepEqual(got, []string{"wg0"}) {
		t.Fatal(got)
	}
}

func TestRouteFailoverAndRecovery(t *testing.T) {
	for _, family := range []int{nl.FAMILY_V4, nl.FAMILY_V6} {
		t.Run(map[int]string{nl.FAMILY_V4: "IPv4", nl.FAMILY_V6: "IPv6"}[family], func(t *testing.T) {
			links := map[string]*netlink.Dummy{
				"wg0":  {LinkAttrs: netlink.LinkAttrs{Name: "wg0", Index: 1, Flags: net.FlagUp | net.FlagPointToPoint}},
				"nwg0": {LinkAttrs: netlink.LinkAttrs{Name: "nwg0", Index: 2, Flags: net.FlagUp | net.FlagPointToPoint}},
			}
			nh := &Helper{}
			nh.SetInterfacePriorities([]string{"wg0", "nwg0"})
			deleted := false
			unavailable := 0
			r := &IPSetToLink{nh: nh, ifaceName: "wg0", table: 100, routeOps: &routeOperations{
				linkByName: func(name string) (netlink.Link, error) {
					if link, ok := links[name]; ok {
						return link, nil
					}
					return nil, netlink.LinkNotFoundError{}
				},
				replace: func(route *netlink.Route) error {
					if route.LinkIndex == unavailable {
						return unix.ENODEV
					}
					return nil
				},
				delete: func(route *netlink.Route) error { deleted = true; return unix.ESRCH },
			}}
			var current *netlink.Route
			check := func(want int) {
				t.Helper()
				var err error
				current, err = r.selectRoute(family, current)
				if err != nil {
					t.Fatal(err)
				}
				if want == 0 {
					if current != nil {
						t.Fatalf("expected blackhole, got %v", current)
					}
					return
				}
				if current == nil || current.LinkIndex != want || current.Family != family || current.Table != 100 {
					t.Fatalf("want interface %d, got %v", want, current)
				}
			}
			check(1)
			links["wg0"].OperState = netlink.OperDown
			check(2)
			links["wg0"].OperState = netlink.OperUnknown
			check(1)
			links["wg0"].Flags = net.FlagPointToPoint
			check(2)
			links["nwg0"].Flags = net.FlagPointToPoint
			check(0)
			if !deleted {
				t.Fatal("stale route not removed")
			}
			links["nwg0"].Flags |= net.FlagUp
			check(2)
			links["wg0"].Flags |= net.FlagUp
			check(1)
			unavailable = 1
			check(2)
			delete(links, "wg0")
			check(2)
			nh.SetInterfacePriorities(nil)
			check(0)
		})
	}
}
