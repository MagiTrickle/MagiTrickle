package interfaces

import (
	"net"
	"testing"

	"magitrickle/constant"
)

func TestListAndFilterManaged(t *testing.T) {
	oldIgnored := constant.IgnoredInterfaces
	constant.IgnoredInterfaces = append([]string{"ign0"}, oldIgnored...)
	t.Cleanup(func() { constant.IgnoredInterfaces = oldIgnored })

	in := []net.Interface{
		{Name: "eth0", Flags: net.FlagUp | net.FlagBroadcast},
		{Name: "wg0", Flags: net.FlagUp | net.FlagPointToPoint},
		{Name: "ign0", Flags: net.FlagUp | net.FlagPointToPoint},
	}
	got := filterManaged(in)
	if len(got) != 1 || got[0].Name != "wg0" {
		t.Fatalf("filterManaged = %+v, want [wg0]", got)
	}

	if _, err := List(true); err != nil {
		t.Fatalf("List(true): %v", err)
	}
	if _, err := List(false); err != nil {
		t.Fatalf("List(false): %v", err)
	}
}
