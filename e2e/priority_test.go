package e2e

import (
	"strings"
	"testing"
)

// A group and a subscription cover one address: the one with the higher priority gets the traffic. The traffic
// itself is checked, not only the order of the rules (see fakeIPNetwork).
func TestPriorityDecidesWhereTheTrafficGoes(t *testing.T) {
	fakeIPNetwork(t)
	SetZone(t, ZoneRecord{Name: "priority.test", Type: "A", Value: cdnAddr4})
	// The config has no priorities, like one saved by an older version.
	StartDaemonRaw(t, DaemonConfig{ShowAll: true, Subscriptions: `  - id: 5ab5c000
    name: block
    interface: blackhole
    enable: true
    url: http://127.0.0.1:1/never-fetched
    interval: 0
    rules:
      - id: 5ab5c001
        rule: 203.0.113.0/24
        type: subnet
        enable: true
`}.YAML())
	group := vpnGroup(t, "vpn", "domain", "priority.test")
	addr := one(t, "priority.test", "A")
	sub := api.Subscriptions(t)[0]
	if group.Priority == nil || *group.Priority != 300 || sub.Priority == nil || *sub.Priority != 100 {
		t.Fatalf("default priorities: group %+v, subscription %+v", group, sub)
	}

	setSub := func(priority int) {
		t.Helper()
		sub.Priority = &priority
		api.OK(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{sub}}, nil)
	}
	expectBlocked := func(what string) {
		t.Helper()
		if got := askCDN(addr); !strings.HasPrefix(got, "no answer") {
			t.Errorf("%s: got %q, want the subscription to drop the traffic\n%s", what, got, strings.Join(mtRules(t, "mangle", false), "\n"))
		}
	}

	expectPath(t, "default priorities", addr, "mtvpn1")
	setSub(301)
	expectBlocked("subscription above the group")
	setSub(300)
	expectPath(t, "equal priorities", addr, "mtvpn1")

	group.Priority = ptr(299)
	api.OK(t, "PUT", "/groups/"+group.ID+"?save=true", group, nil)
	expectBlocked("group below the subscription")

	// Both non-default priorities survive a restart.
	Restart(t)
	if g, s := api.Group(t, group.ID), api.Subscriptions(t)[0]; g.Priority == nil || *g.Priority != 299 || s.Priority == nil || *s.Priority != 300 {
		t.Fatalf("priorities after restart: group %+v, subscription %+v", g, s)
	}
	one(t, "priority.test", "A")
	expectBlocked("group below the subscription after a restart")

	// PUT /subscriptions without priority keeps the stored value.
	sub.Priority = nil
	api.OK(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{sub}}, nil)
	if got := api.Subscriptions(t)[0]; got.Priority == nil || *got.Priority != 300 {
		t.Errorf("PUT /subscriptions without priority changed it: %+v", got)
	}
}

// Among groups with the same priority the later one in the list wins, as before priorities.
func TestPriorityOrdersGroups(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	first := api.CreateGroup(t, Group{Name: "first", Interface: wan, Enable: ptr(true)})
	second := api.CreateGroup(t, Group{Name: "second", Interface: wan, Enable: ptr(true)})
	expectOrder := func(what string, ids ...string) {
		t.Helper()
		var want, got []string
		for _, id := range ids {
			want = append(want, "-A MT_ROUTING -j "+routeChain(id))
		}
		for _, l := range mtRules(t, "mangle", false) {
			if strings.HasPrefix(l, "-A MT_ROUTING ") {
				got = append(got, strings.TrimSpace(l))
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", what, got, want)
		}
	}

	expectOrder("equal priorities", first.ID, second.ID)
	first.Priority = ptr(301)
	api.OK(t, "PUT", "/groups/"+first.ID, first, nil)
	expectOrder("first group raised", second.ID, first.ID)

	// A client that knows nothing about priorities does not reset them.
	first.Priority, first.Name = nil, "renamed"
	api.OK(t, "PUT", "/groups/"+first.ID, first, nil)
	expectOrder("update without priority", second.ID, first.ID)
	api.OK(t, "PUT", "/groups", map[string]any{"groups": []Group{first, second}}, nil)
	expectOrder("bulk update without priority", second.ID, first.ID)

	for _, priority := range []int{-1, 0, 1000, 70000} {
		first.Priority = &priority
		if c := api.Status(t, "POST", "/groups", Group{Name: "bad", Interface: wan, Priority: &priority}); c != 400 {
			t.Errorf("POST group with priority %d = %d, want 400", priority, c)
		}
		if c := api.Status(t, "PUT", "/groups/"+first.ID, first); c != 400 {
			t.Errorf("PUT group with priority %d = %d, want 400", priority, c)
		}
		if c := api.Status(t, "PUT", "/groups", map[string]any{"groups": []Group{first, second}}); c != 400 {
			t.Errorf("PUT groups with priority %d = %d, want 400", priority, c)
		}
		badSub := Subscription{Name: "s", Interface: wan, URL: listURL + "x", Priority: &priority}
		if c := api.Status(t, "POST", "/subscriptions", badSub); c != 400 {
			t.Errorf("POST subscription with priority %d = %d, want 400", priority, c)
		}
		if c := api.Status(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{badSub}}); c != 400 {
			t.Errorf("PUT subscriptions with priority %d = %d, want 400", priority, c)
		}
	}
	if got := api.Group(t, first.ID); *got.Priority != 301 {
		t.Errorf("rejected PUT changed the priority to %d", *got.Priority)
	}
}
