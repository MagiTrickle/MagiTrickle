//go:build testing

package netfilterTools

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

type fakeNLHandle struct {
	mu sync.Mutex

	rules  []netlink.Rule
	routes []netlink.Route
	links  map[string]netlink.Link
	sets   map[string][]netlink.IPSetEntry

	ruleListErr   error
	ruleAddErr    func(*netlink.Rule) error
	ruleDelErr    func(*netlink.Rule) error
	routeListErr  func(family int, filter *netlink.Route) error
	routeAddErr   func(*netlink.Route) error
	routeDelErr   func(*netlink.Route) error
	linkByNameErr func(string) error

	ipsetCreateErr  func(name string) error
	ipsetDestroyErr func(name string) error
	ipsetDelErr     func(name string) error
	ipsetListErr    func(name string) error
	ipsetListAllErr error
	ipsetSwapErr    func(from, to string) error

	closed bool
}

func newFakeNLHandle() *fakeNLHandle {
	return &fakeNLHandle{
		links: make(map[string]netlink.Link),
		sets:  make(map[string][]netlink.IPSetEntry),
	}
}

func (f *fakeNLHandle) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func (f *fakeNLHandle) RuleList(family int) ([]netlink.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ruleListErr != nil {
		return nil, f.ruleListErr
	}
	var out []netlink.Rule
	for _, r := range f.rules {
		if family == nl.FAMILY_ALL || r.Family == family {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeNLHandle) RuleAdd(rule *netlink.Rule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ruleAddErr != nil {
		if err := f.ruleAddErr(rule); err != nil {
			return err
		}
	}
	f.rules = append(f.rules, *rule)
	return nil
}

func (f *fakeNLHandle) RuleDel(rule *netlink.Rule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ruleDelErr != nil {
		if err := f.ruleDelErr(rule); err != nil {
			return err
		}
	}
	for i := range f.rules {
		cur := &f.rules[i]
		if cur.Mark == rule.Mark && cur.Table == rule.Table && cur.IifName == rule.IifName &&
			cur.SuppressPrefixlen == rule.SuppressPrefixlen && (rule.Family == 0 || cur.Family == rule.Family) {
			f.rules = slices.Delete(f.rules, i, i+1)
			return nil
		}
	}
	return unix.ENOENT
}

func (f *fakeNLHandle) RouteListFiltered(family int, filter *netlink.Route, filterMask uint64) ([]netlink.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routeListErr != nil {
		if err := f.routeListErr(family, filter); err != nil {
			return nil, err
		}
	}
	var out []netlink.Route
	for _, r := range f.routes {
		if family != nl.FAMILY_ALL && r.Family != family {
			continue
		}
		if filter != nil {
			if filterMask&netlink.RT_FILTER_OIF != 0 && r.LinkIndex != filter.LinkIndex {
				continue
			}
			if filterMask&netlink.RT_FILTER_TABLE != 0 && filter.Table != 0 && r.Table != filter.Table {
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func sameRoute(a, b *netlink.Route) bool {
	if a.Table != b.Table || a.Priority != b.Priority || a.Family != b.Family ||
		a.Type != b.Type || a.LinkIndex != b.LinkIndex || !a.Gw.Equal(b.Gw) {
		return false
	}
	if a.Dst == nil && b.Dst == nil {
		return true
	}
	if a.Dst == nil || b.Dst == nil {
		return false
	}
	return a.Dst.String() == b.Dst.String()
}

func (f *fakeNLHandle) RouteAdd(route *netlink.Route) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routeAddErr != nil {
		if err := f.routeAddErr(route); err != nil {
			return err
		}
	}
	for i := range f.routes {
		if sameRoute(&f.routes[i], route) {
			return unix.EEXIST
		}
	}
	f.routes = append(f.routes, *route)
	return nil
}

func (f *fakeNLHandle) RouteDel(route *netlink.Route) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routeDelErr != nil {
		if err := f.routeDelErr(route); err != nil {
			return err
		}
	}
	for i := range f.routes {
		if sameRoute(&f.routes[i], route) {
			f.routes = slices.Delete(f.routes, i, i+1)
			return nil
		}
	}
	return unix.ESRCH
}

func (f *fakeNLHandle) LinkByName(name string) (netlink.Link, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.linkByNameErr != nil {
		if err := f.linkByNameErr(name); err != nil {
			return nil, err
		}
	}
	if l, ok := f.links[name]; ok {
		return l, nil
	}
	return nil, netlink.LinkNotFoundError{}
}

func (f *fakeNLHandle) IpsetCreate(name, _ string, _ netlink.IpsetCreateOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetCreateErr != nil {
		if err := f.ipsetCreateErr(name); err != nil {
			return err
		}
	}
	if _, exists := f.sets[name]; exists {
		return unix.EEXIST
	}
	f.sets[name] = nil
	return nil
}

func (f *fakeNLHandle) IpsetDestroy(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetDestroyErr != nil {
		if err := f.ipsetDestroyErr(name); err != nil {
			return err
		}
	}
	if _, exists := f.sets[name]; !exists {
		return os.ErrNotExist
	}
	delete(f.sets, name)
	return nil
}

func (f *fakeNLHandle) IpsetDel(name string, entry *netlink.IPSetEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetDelErr != nil {
		if err := f.ipsetDelErr(name); err != nil {
			return err
		}
	}
	entries := f.sets[name]
	for i := range entries {
		if entries[i].IP.Equal(entry.IP) && entries[i].CIDR == entry.CIDR {
			f.sets[name] = slices.Delete(entries, i, i+1)
			return nil
		}
	}
	return nl.IPSetError(nl.IPSET_ERR_EXIST)
}

func (f *fakeNLHandle) IpsetList(name string) (*netlink.IPSetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetListErr != nil {
		if err := f.ipsetListErr(name); err != nil {
			return nil, err
		}
	}
	entries, exists := f.sets[name]
	if !exists {
		return nil, os.ErrNotExist
	}
	return &netlink.IPSetResult{SetName: name, Entries: slices.Clone(entries)}, nil
}

func (f *fakeNLHandle) IpsetListAll() ([]netlink.IPSetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetListAllErr != nil {
		return nil, f.ipsetListAllErr
	}
	out := make([]netlink.IPSetResult, 0, len(f.sets))
	for name, entries := range f.sets {
		out = append(out, netlink.IPSetResult{SetName: name, Entries: slices.Clone(entries)})
	}
	return out, nil
}

func (f *fakeNLHandle) IpsetSwap(from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipsetSwapErr != nil {
		if err := f.ipsetSwapErr(from, to); err != nil {
			return err
		}
	}
	a, okA := f.sets[from]
	b, okB := f.sets[to]
	if !okA || !okB {
		return os.ErrNotExist
	}
	f.sets[from], f.sets[to] = b, a
	return nil
}

type fakeIPSetAdder struct {
	mu          sync.Mutex
	singleCalls int
	batchCalls  int
	singleErr   func(setName string, ip []byte, cidr uint8, timeout uint32) error
	batchErr    func(setName string, entries []ipsetBatchEntry) error
	nl          *fakeNLHandle
	closed      bool
}

func (a *fakeIPSetAdder) addSingle(setName string, _ uint16, ip []byte, cidr uint8, timeout uint32) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.singleCalls++
	if a.singleErr != nil {
		if err := a.singleErr(setName, ip, cidr, timeout); err != nil {
			return err
		}
	}
	if a.nl != nil {
		a.nl.mu.Lock()
		t := timeout
		a.nl.sets[setName] = append(a.nl.sets[setName], netlink.IPSetEntry{
			IP:      slices.Clone(ip),
			CIDR:    cidr,
			Timeout: &t,
		})
		a.nl.mu.Unlock()
	}
	return nil
}

func (a *fakeIPSetAdder) addBatch(setName string, _ uint16, entries []ipsetBatchEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.batchCalls++
	if a.batchErr != nil {
		if err := a.batchErr(setName, entries); err != nil {
			return err
		}
	}
	if a.nl != nil {
		a.nl.mu.Lock()
		for _, e := range entries {
			t := e.timeout
			a.nl.sets[setName] = append(a.nl.sets[setName], netlink.IPSetEntry{
				IP:      slices.Clone(e.ip),
				CIDR:    e.cidr,
				Timeout: &t,
			})
		}
		a.nl.mu.Unlock()
	}
	return nil
}

func (a *fakeIPSetAdder) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
}

func newMockHelper(t *testing.T, v4, v6 bool) (*Helper, *fakeNLHandle, *fakeIPSetAdder, *iptables.FakeIPTables, *iptables.FakeIPTables) {
	t.Helper()
	var ipt4, ipt6 *iptables.IPTables
	var f4, f6 *iptables.FakeIPTables
	if v4 {
		f4 = iptables.NewFakeIPTables(iptables.ProtocolIPv4)
		ipt4 = iptables.NewIPTables(f4)
		for _, tc := range [][2]string{{"filter", "FORWARD"}, {"mangle", "PREROUTING"}, {"mangle", "POSTROUTING"}, {"nat", "PREROUTING"}, {"nat", "POSTROUTING"}} {
			_ = ipt4.RegisterChainPatch(tc[0], tc[1])
		}
	}
	if v6 {
		f6 = iptables.NewFakeIPTables(iptables.ProtocolIPv6)
		ipt6 = iptables.NewIPTables(f6)
		for _, tc := range [][2]string{{"filter", "FORWARD"}, {"mangle", "PREROUTING"}, {"mangle", "POSTROUTING"}, {"nat", "PREROUTING"}, {"nat", "POSTROUTING"}} {
			_ = ipt6.RegisterChainPatch(tc[0], tc[1])
		}
	}
	nlh := newFakeNLHandle()
	adder := &fakeIPSetAdder{nl: nlh}
	nh := &Helper{
		ChainPrefix: "MT_",
		IpsetPrefix: "mt_",
		IPTables4:   ipt4,
		IPTables6:   ipt6,
		StartIdx:    1000,
		nlHandle:    nlh,
		ipsetNL:     adder,
	}
	return nh, nlh, adder, f4, f6
}

func TestIPSetToLinkLifecycleAndNetlinkHooks(t *testing.T) {
	t.Run("PtP interface, FakeIP rules, hooks, refresh and disable", func(t *testing.T) {
		nh, nlh, _, _, _ := newMockHelper(t, true, true)
		nh.FakeIP = true
		// Occupy mark 1000 and table 1001 so allocation skips to 1002.
		nlh.rules = append(nlh.rules, netlink.Rule{Mark: 1000, Table: 1000, Family: nl.FAMILY_V4})
		nlh.routes = append(nlh.routes, netlink.Route{Table: 1001, Family: nl.FAMILY_V4})
		wg := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 7, Name: "wg0", Flags: net.FlagUp | net.FlagPointToPoint}}
		nlh.links["wg0"] = wg

		link := nh.IPSetToLink("g1-0", "wg0", "mt_g1-0")
		if err := link.Enable(); err != nil {
			t.Fatalf("Enable: %v", err)
		}
		// Double Enable is a no-op.
		if err := link.Enable(); err != nil {
			t.Fatalf("second Enable: %v", err)
		}
		if link.Mark() != 1002 || link.table != 1002 {
			t.Fatalf("mark=%d table=%d, want 1002", link.Mark(), link.table)
		}
		// 2 families x (main fwmark + FakeIP reply rule) = 4 rules.
		if len(link.ipRules) != 4 {
			t.Fatalf("ipRules len = %d, want 4", len(link.ipRules))
		}
		// Verify reply rule carries SuppressPrefixlen=0 and RT_TABLE_MAIN.
		if link.ipRules[1].IifName != "wg0" || link.ipRules[1].Table != unix.RT_TABLE_MAIN || link.ipRules[1].SuppressPrefixlen != 0 {
			t.Fatalf("unexpected reply rule: %+v", link.ipRules[1])
		}

		// LinkUpHook for another interface is ignored; for wg0 re-applies route cleanly.
		other := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 8, Name: "wg1", Flags: net.FlagUp}}
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: other}); err != nil {
			t.Fatal(err)
		}
		// Recreate wg0 with a new LinkIndex -> old route deleted, new route added.
		wgNew := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 9, Name: "wg0", Flags: net.FlagUp | net.FlagPointToPoint}}
		nlh.links["wg0"] = wgNew
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: wgNew}); err != nil {
			t.Fatalf("LinkUpHook after recreate: %v", err)
		}
		if link.ip4Route[1].LinkIndex != 9 || link.ip6Route[1].LinkIndex != 9 {
			t.Fatalf("routes not updated to new LinkIndex: v4=%+v v6=%+v", link.ip4Route[1], link.ip6Route[1])
		}

		// AddrChangeHook ignores mismatched LinkIndex and updates matching LinkIndex.
		if err := link.AddrChangeHook(netlink.AddrUpdate{LinkIndex: 99}); err != nil {
			t.Fatal(err)
		}
		if err := link.AddrChangeHook(netlink.AddrUpdate{LinkIndex: 9}); err != nil {
			t.Fatalf("AddrChangeHook: %v", err)
		}

		// Refresh restores missing rules without duplicating existing ones.
		if err := link.Refresh(); err != nil {
			t.Fatalf("Refresh (steady): %v", err)
		}
		// Delete only IPv4 reply rule -> only reply rule restored.
		if err := nlh.RuleDel(link.ipRules[1]); err != nil {
			t.Fatal(err)
		}
		if err := link.Refresh(); err != nil {
			t.Fatalf("Refresh (reply missing): %v", err)
		}
		rules4, _ := nlh.RuleList(nl.FAMILY_V4)
		if !ruleExists(rules4, link.ipRules[0]) || !ruleExists(rules4, link.ipRules[1]) {
			t.Fatalf("rules not restored: %+v", rules4)
		}

		// Delete main rule too -> both restored.
		_ = nlh.RuleDel(link.ipRules[0])
		if err := link.Refresh(); err != nil {
			t.Fatalf("Refresh (main missing): %v", err)
		}

		// Disable cleans routes, rules, and stages chain deletions; second Disable is a no-op.
		if err := link.Disable(); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		if err := link.Disable(); err != nil {
			t.Fatalf("second Disable: %v", err)
		}
		// Hooks when disabled are no-ops.
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: wgNew}); err != nil {
			t.Fatal(err)
		}
		if err := link.AddrChangeHook(netlink.AddrUpdate{LinkIndex: 9}); err != nil {
			t.Fatal(err)
		}
		if err := link.Refresh(); err != nil {
			t.Fatal(err)
		}
		// Helper.Close closes both handles safely (and nil Helper.Close is safe).
		nh.Close()
		var nilNH *Helper
		nilNH.Close()
		if !nlh.closed {
			t.Error("nlHandle was not closed")
		}
	})

	t.Run("non-PtP interface gateway discovery, change, ENODEV and errors", func(t *testing.T) {
		nh, nlh, _, _, _ := newMockHelper(t, true, true)
		eth := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 3, Name: "eth0", Flags: net.FlagUp}}
		nlh.links["eth0"] = eth
		nlh.routes = append(nlh.routes, netlink.Route{
			LinkIndex: 3, Family: nl.FAMILY_V4, Table: 254, Gw: net.IPv4(10, 0, 2, 2),
		})
		// IPv6 has no gateway and returns ENODEV on RouteAdd.
		nlh.routeAddErr = func(r *netlink.Route) error {
			if r.Family == nl.FAMILY_V6 && r.Type != unix.RTN_BLACKHOLE {
				return unix.ENODEV
			}
			return nil
		}

		link := nh.IPSetToLink("eth-0", "eth0", "mt_eth-0")
		if err := link.Enable(); err != nil {
			t.Fatalf("Enable eth0: %v", err)
		}
		if link.ip4Route[1] == nil || !link.ip4Route[1].Gw.Equal(net.IPv4(10, 0, 2, 2)) {
			t.Fatalf("v4 gw route = %+v", link.ip4Route[1])
		}
		if link.ip6Route[1] != nil {
			t.Fatalf("expected nil v6 route on ENODEV, got %+v", link.ip6Route[1])
		}

		// Gateway changes -> old route deleted, new route installed.
		nlh.routes[0].Gw = net.IPv4(10, 0, 2, 3)
		if err := link.Refresh(); err != nil {
			t.Fatalf("Refresh gw change: %v", err)
		}
		if !link.ip4Route[1].Gw.Equal(net.IPv4(10, 0, 2, 3)) {
			t.Fatalf("updated gw = %v, want 10.0.2.3", link.ip4Route[1].Gw)
		}

		// Gateway disappears temporarily -> EEXIST keeps previous route with gw.
		nlh.routes = slices.DeleteFunc(nlh.routes, func(r netlink.Route) bool { return r.Table == 254 })
		nlh.routeAddErr = func(r *netlink.Route) error {
			if r.Family == nl.FAMILY_V4 && r.Type != unix.RTN_BLACKHOLE && r.Gw == nil {
				return unix.EEXIST
			}
			if r.Family == nl.FAMILY_V6 && r.Type != unix.RTN_BLACKHOLE {
				return unix.ENODEV
			}
			return nil
		}
		if err := link.Refresh(); err != nil {
			t.Fatalf("Refresh without gw: %v", err)
		}
		if !link.ip4Route[1].Gw.Equal(net.IPv4(10, 0, 2, 3)) {
			t.Fatalf("previous gw lost on EEXIST: %+v", link.ip4Route[1])
		}

		// Link recreated and ENODEV after deleting old route clears current route.
		eth2 := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 4, Name: "eth0", Flags: net.FlagUp}}
		nlh.links["eth0"] = eth2
		nlh.routeAddErr = func(r *netlink.Route) error {
			if r.Type != unix.RTN_BLACKHOLE {
				return unix.ENODEV
			}
			return nil
		}
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: eth2}); err != nil {
			t.Fatalf("LinkUpHook ENODEV: %v", err)
		}
		if link.ip4Route[1] != nil {
			t.Fatalf("expected nil v4 route after delete+ENODEV, got %+v", link.ip4Route[1])
		}

		// RouteDel non-ESRCH/ENODEV error propagates.
		link.ip4Route[1] = &netlink.Route{LinkIndex: 3, Family: nl.FAMILY_V4, Table: link.table}
		nlh.routeDelErr = func(*netlink.Route) error { return unix.EPERM }
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: eth2}); err == nil {
			t.Fatal("expected RouteDel error")
		}
		nlh.routeDelErr = nil

		// RouteAdd unexpected error propagates.
		nlh.routeAddErr = func(r *netlink.Route) error {
			if r.Type != unix.RTN_BLACKHOLE {
				return unix.EINVAL
			}
			return nil
		}
		link.ip4Route[1] = nil
		if err := link.LinkUpHook(netlink.LinkUpdate{Link: eth2}); err == nil {
			t.Fatal("expected RouteAdd EINVAL error")
		}
		nlh.routeAddErr = nil

		// AddrChangeHook LinkByName error.
		nlh.linkByNameErr = func(string) error { return errors.New("nl down") }
		if err := link.AddrChangeHook(netlink.AddrUpdate{LinkIndex: 4}); err == nil {
			t.Fatal("expected AddrChangeHook LinkByName error")
		}
		nlh.linkByNameErr = nil

		// ensureIPRules errors: RuleList failure & RuleAdd failure.
		nlh.ruleListErr = errors.New("rule list fail")
		if err := link.ensureIPRules(); err == nil {
			t.Fatal("expected RuleList error")
		}
		nlh.ruleListErr = nil
		_ = nlh.RuleDel(link.ipRules[0])
		nlh.ruleAddErr = func(*netlink.Rule) error { return errors.New("rule add fail") }
		if err := link.ensureIPRules(); err == nil {
			t.Fatal("expected RuleAdd restore error")
		}
		nlh.ruleAddErr = nil

		// deleteIPRule & deleteIPRoute non-ENOENT/ESRCH errors propagate.
		nlh.ruleDelErr = func(*netlink.Rule) error { return unix.EPERM }
		nlh.routeDelErr = func(*netlink.Route) error { return unix.EPERM }
		if err := link.Disable(); err == nil {
			t.Fatal("expected Disable errors")
		}
	})

	t.Run("Blackhole, missing/down interface, DSCP, and Enable rollbacks", func(t *testing.T) {
		nh, nlh, _, _, _ := newMockHelper(t, true, true)
		bh := nh.IPSetToLink("bh-0", Blackhole, "mt_bh-0")
		if err := bh.Enable(); err != nil {
			t.Fatalf("Blackhole Enable: %v", err)
		}
		if err := bh.AddrChangeHook(netlink.AddrUpdate{LinkIndex: 1}); err != nil {
			t.Fatal(err)
		}
		_ = bh.Disable()

		// Interface not found -> Enable succeeds (caught later by netlink).
		late := nh.IPSetToLink("late-0", "missing0", "mt_late-0")
		late.SetDSCPMask(1 << 26)
		if err := late.Enable(); err != nil {
			t.Fatalf("missing interface Enable: %v", err)
		}
		_ = late.Disable()

		// Interface down -> Enable succeeds without device route.
		nlh.links["down0"] = &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 5, Name: "down0", Flags: 0}}
		down := nh.IPSetToLink("down-0", "down0", "mt_down-0")
		if err := down.Enable(); err != nil {
			t.Fatalf("down interface Enable: %v", err)
		}
		if down.ip4Route[1] != nil {
			t.Error("expected no device route for down interface")
		}
		_ = down.Disable()

		// Error rollbacks in Enable: RuleList, RouteListFiltered, RuleAdd, blackhole RouteAdd v4/v6, LinkByName.
		for _, tc := range []struct {
			name  string
			setup func()
			clear func()
		}{
			{"RuleList", func() { nlh.ruleListErr = errors.New("boom") }, func() { nlh.ruleListErr = nil }},
			{"RouteList", func() {
				nlh.routeListErr = func(int, *netlink.Route) error { return errors.New("boom") }
			}, func() { nlh.routeListErr = nil }},
			{"RuleAdd", func() {
				nlh.ruleAddErr = func(*netlink.Rule) error { return errors.New("boom") }
			}, func() { nlh.ruleAddErr = nil }},
			{"RouteAdd v4 blackhole", func() {
				nlh.routeAddErr = func(r *netlink.Route) error {
					if r.Family == nl.FAMILY_V4 {
						return errors.New("boom")
					}
					return nil
				}
			}, func() { nlh.routeAddErr = nil }},
			{"RouteAdd v6 blackhole", func() {
				nlh.routeAddErr = func(r *netlink.Route) error {
					if r.Family == nl.FAMILY_V6 {
						return errors.New("boom")
					}
					return nil
				}
			}, func() { nlh.routeAddErr = nil }},
			{"LinkByName", func() {
				nlh.linkByNameErr = func(string) error { return errors.New("perm") }
			}, func() { nlh.linkByNameErr = nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tc.setup()
				defer tc.clear()
				l := nh.IPSetToLink("err-0", "down0", "mt_err-0")
				if err := l.Enable(); err == nil {
					t.Fatal("expected Enable error")
				}
				if l.enabled.Load() {
					t.Error("link remained enabled after failed Enable")
				}
			})
		}

		// ensureIPRules with empty ipRules is a no-op.
		empty := nh.IPSetToLink("e-0", "down0", "mt_e-0")
		if err := empty.ensureIPRules(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestIPSetFullLifecycleMockNetlink(t *testing.T) {
	nh, nlh, adder, _, _ := newMockHelper(t, true, true)
	nh.MaxElements = 4096

	set := nh.IPSet("aabbccdd-0")
	if set.maxElem() != 4096 {
		t.Fatalf("maxElem = %d, want 4096", set.maxElem())
	}

	// Enable / idempotent Enable.
	if err := set.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if err := set.Enable(); err != nil {
		t.Fatalf("second Enable: %v", err)
	}

	// AddIPv4Subnet / AddIPv6Subnet + freshness dedup + hash-full error formatting.
	now := int64(100)
	set.nowFn = func() int64 { return now }
	ttl := uint32(120)
	v4 := IPv4Subnet{Address: [4]byte{198, 51, 100, 1}}
	v6 := IPv6Subnet{Address: [16]byte{0x20, 0x01, 0x0d, 0xb8, 15: 1}}
	if err := set.AddIPv4Subnet(v4, &ttl); err != nil {
		t.Fatalf("AddIPv4Subnet: %v", err)
	}
	// Second call while fresh skips sender.
	before := adder.singleCalls
	if err := set.AddIPv4Subnet(v4, &ttl); err != nil || adder.singleCalls != before {
		t.Fatalf("fresh AddIPv4Subnet not skipped: err=%v delta=%d", err, adder.singleCalls-before)
	}
	if err := set.AddIPv6Subnet(v6, &ttl); err != nil {
		t.Fatalf("AddIPv6Subnet: %v", err)
	}
	before = adder.singleCalls
	if err := set.AddIPv6Subnet(v6, &ttl); err != nil || adder.singleCalls != before {
		t.Fatalf("fresh AddIPv6Subnet not skipped: err=%v delta=%d", err, adder.singleCalls-before)
	}

	// Hash-full error mentions maxelem.
	adder.singleErr = func(string, []byte, uint8, uint32) error { return ipsetErrHashFull }
	if err := set.AddIPv4Subnet(IPv4Subnet{Address: [4]byte{198, 51, 100, 2}}, nil); err == nil || !strings.Contains(err.Error(), "maxelem=4096") {
		t.Fatalf("v4 hash full err = %v", err)
	}
	if err := set.AddIPv6Subnet(IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 2}}, nil); err == nil || !strings.Contains(err.Error(), "maxelem=4096") {
		t.Fatalf("v6 hash full err = %v", err)
	}
	adder.singleErr = func(string, []byte, uint8, uint32) error { return errors.New("io fail") }
	if err := set.AddIPv4Subnet(IPv4Subnet{Address: [4]byte{198, 51, 100, 2}}, nil); err == nil {
		t.Fatal("expected v4 generic error")
	}
	if err := set.AddIPv6Subnet(IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 2}}, nil); err == nil {
		t.Fatal("expected v6 generic error")
	}
	adder.singleErr = nil

	// AddIPv4Batch / AddIPv6Batch: single, multi, batch fallback with partial errors, >256 chunking.
	if err := set.AddIPv4Batch([]IPv4Entry{{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 1}}, Timeout: 30}}); err != nil {
		t.Fatalf("AddIPv4Batch(1): %v", err)
	}
	if err := set.AddIPv6Batch([]IPv6Entry{{Subnet: IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 9}}, Timeout: 30}}); err != nil {
		t.Fatalf("AddIPv6Batch(1): %v", err)
	}
	batchErr := errors.New("batch unsupported")
	adder.batchErr = func(string, []ipsetBatchEntry) error { return batchErr }
	adder.singleErr = func(_ string, ip []byte, _ uint8, _ uint32) error {
		if ip[len(ip)-1] == 10 || ip[len(ip)-1] == 11 {
			return errors.New("bad ip")
		}
		return nil
	}
	err := set.AddIPv4Batch([]IPv4Entry{
		{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 10}}, Timeout: 60},
		{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 11}}, Timeout: 60},
		{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 12}}, Timeout: 60},
	})
	if err == nil || !strings.Contains(err.Error(), "and 1 more") {
		t.Fatalf("batch fallback err = %v, want 'and 1 more'", err)
	}
	// Single-item batch error via AddIPv4Batch(2 entries where 1 is already fresh).
	adder.batchErr = nil
	err = set.AddIPv4Batch([]IPv4Entry{
		{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 12}}, Timeout: 60}, // fresh
		{Subnet: IPv4Subnet{Address: [4]byte{10, 0, 0, 10}}, Timeout: 60}, // fails in single path
	})
	if err == nil {
		t.Fatal("expected single pending item error in addEntriesBatch")
	}
	adder.singleErr = nil

	// > ipsetBatchSize triggers intermediate flush.
	big := make([]IPv4Entry, ipsetBatchSize+2)
	for i := range big {
		big[i] = IPv4Entry{Subnet: IPv4Subnet{Address: [4]byte{172, 16, byte(i >> 8), byte(i)}}, Timeout: 60}
	}
	beforeBatch := adder.batchCalls
	if err := set.AddIPv4Batch(big); err != nil {
		t.Fatalf("big AddIPv4Batch: %v", err)
	}
	if adder.batchCalls-beforeBatch != 2 {
		t.Fatalf("big batchCalls = %d, want 2", adder.batchCalls-beforeBatch)
	}

	// AddIPv4Subnets / AddIPv6Subnets.
	if err := set.AddIPv4Subnets(map[IPv4Subnet]IPSetTimeout{
		{Address: [4]byte{192, 0, 2, 1}}: nil,
		{Address: [4]byte{192, 0, 2, 2}}: &ttl,
	}); err != nil {
		t.Fatalf("AddIPv4Subnets: %v", err)
	}
	if err := set.AddIPv6Subnets(map[IPv6Subnet]IPSetTimeout{
		{Address: [16]byte{0x20, 0x01, 15: 3}}: nil,
		{Address: [16]byte{0x20, 0x01, 15: 4}}: &ttl,
	}); err != nil {
		t.Fatalf("AddIPv6Subnets: %v", err)
	}

	// ListIPv4Subnets / ListIPv6Subnets normalize host CIDRs (32/128 -> 0) and zero timeout -> nil.
	zero := uint32(0)
	nlh.sets["mt_aabbccdd-0_4"] = []netlink.IPSetEntry{
		{IP: net.IPv4(192, 0, 2, 1).To4(), CIDR: 32, Timeout: &zero},
		{IP: net.IPv4(192, 0, 2, 0).To4(), CIDR: 24, Timeout: &ttl},
		{IP: []byte{1, 2}, CIDR: 0}, // invalid len ignored
	}
	nlh.sets["mt_aabbccdd-0_6"] = []netlink.IPSetEntry{
		{IP: net.ParseIP("2001:db8::1").To16(), CIDR: 128, Timeout: &zero},
		{IP: net.ParseIP("2001:db8::").To16(), CIDR: 64, Timeout: &ttl},
		{IP: []byte{1, 2}, CIDR: 0}, // invalid len ignored
	}
	list4, err := set.ListIPv4Subnets()
	if err != nil || len(list4) != 2 || list4[IPv4Subnet{Address: [4]byte{192, 0, 2, 1}}] != nil {
		t.Fatalf("ListIPv4Subnets = (%v, %v)", list4, err)
	}
	list6, err := set.ListIPv6Subnets()
	if err != nil || len(list6) != 2 {
		t.Fatalf("ListIPv6Subnets = (%v, %v)", list6, err)
	}

	// List errors propagate.
	nlh.ipsetListErr = func(string) error { return errors.New("list fail") }
	if _, err := set.ListIPv4Subnets(); err == nil {
		t.Fatal("expected ListIPv4Subnets error")
	}
	if _, err := set.ListIPv6Subnets(); err == nil {
		t.Fatal("expected ListIPv6Subnets error")
	}
	nlh.ipsetListErr = nil

	// DelIPv4Subnet / DelIPv6Subnet: existing, missing (IPSET_ERR_EXIST ignored), error.
	if err := set.DelIPv4Subnet(IPv4Subnet{Address: [4]byte{192, 0, 2, 1}}); err != nil {
		t.Fatalf("DelIPv4Subnet: %v", err)
	}
	if err := set.DelIPv6Subnet(IPv6Subnet{Address: [16]byte{0x20, 0x01, 0x0d, 0xb8, 15: 1}}); err != nil {
		t.Fatalf("DelIPv6Subnet: %v", err)
	}
	nlh.ipsetDelErr = func(string) error { return errors.New("del fail") }
	if err := set.DelIPv4Subnet(v4); err == nil {
		t.Fatal("expected DelIPv4Subnet error")
	}
	if err := set.DelIPv6Subnet(v6); err == nil {
		t.Fatal("expected DelIPv6Subnet error")
	}
	nlh.ipsetDelErr = nil

	// Swap: success, v4 fail, v6 fail with rollback, v6 fail + rollback fail.
	other := nh.IPSet("aabbccdd-1")
	if err := other.Enable(); err != nil {
		t.Fatalf("other.Enable: %v", err)
	}
	if err := set.Swap(other); err != nil {
		t.Fatalf("Swap: %v", err)
	}
	if set.Name() != "mt_aabbccdd-1" || other.Name() != "mt_aabbccdd-0" {
		t.Fatalf("names after Swap = (%q, %q)", set.Name(), other.Name())
	}
	nlh.ipsetSwapErr = func(from, _ string) error {
		if strings.HasSuffix(from, "_4") {
			return errors.New("v4 swap fail")
		}
		return nil
	}
	if err := set.Swap(other); err == nil {
		t.Fatal("expected v4 Swap error")
	}
	swaps := 0
	nlh.ipsetSwapErr = func(from, _ string) error {
		swaps++
		if strings.HasSuffix(from, "_6") {
			return errors.New("v6 swap fail")
		}
		return nil
	}
	if err := set.Swap(other); err == nil || swaps != 3 {
		t.Fatalf("v6 swap rollback: err=%v swaps=%d (want 3)", err, swaps)
	}
	// Rollback itself fails too.
	call := 0
	nlh.ipsetSwapErr = func(string, string) error {
		call++
		if call >= 2 {
			return errors.New("fail")
		}
		return nil
	}
	if err := set.Swap(other); err == nil || !strings.Contains(err.Error(), "swap ipv4 ipsets back") {
		t.Fatalf("v6 swap rollback failure err = %v", err)
	}
	nlh.ipsetSwapErr = nil

	// Mismatched families & disabled Swap.
	v4Only := &IPSet{nh: nh, ipsetName: "mt_v4", ipv4: true}
	v4Only.enabled.Store(true)
	if err := set.Swap(v4Only); err == nil {
		t.Fatal("expected family mismatch error")
	}

	// Disable / idempotent Disable; Enable rollback on create/destroy error.
	if err := set.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if err := set.Disable(); err != nil {
		t.Fatalf("second Disable: %v", err)
	}
	// Operations when disabled are no-ops.
	if _, err := set.ListIPv4Subnets(); err != nil {
		t.Fatal(err)
	}
	if _, err := set.ListIPv6Subnets(); err != nil {
		t.Fatal(err)
	}
	if err := set.DelIPv4Subnet(v4); err != nil {
		t.Fatal(err)
	}
	if err := set.DelIPv6Subnet(v6); err != nil {
		t.Fatal(err)
	}

	nlh.ipsetCreateErr = func(name string) error {
		if strings.HasSuffix(name, "_6") {
			return errors.New("no v6")
		}
		return nil
	}
	if err := set.Enable(); err == nil || set.enabled.Load() {
		t.Fatalf("expected Enable create rollback, err=%v enabled=%v", err, set.enabled.Load())
	}
	nlh.ipsetCreateErr = nil

	nlh.ipsetDestroyErr = func(string) error { return errors.New("busy") }
	if err := set.Enable(); err == nil {
		t.Fatal("expected Enable destroy error")
	}
	nlh.ipsetDestroyErr = nil

	// CleanIPSets: empty prefix refused, list error, cleans own sets (new + legacy), keeps foreign.
	if err := (&Helper{}).CleanIPSets(); err == nil {
		t.Fatal("CleanIPSets with empty prefix succeeded")
	}
	nlh.sets["mt_11223344-0_4"] = nil
	nlh.sets["mt_sub-11223344_6"] = nil
	nlh.sets["mt_foreign_4"] = nil
	nlh.sets["other_11223344_4"] = nil
	if err := nh.CleanIPSets(); err != nil {
		t.Fatalf("CleanIPSets: %v", err)
	}
	if _, ok := nlh.sets["mt_11223344-0_4"]; ok {
		t.Error("mt_11223344-0_4 was not destroyed")
	}
	if _, ok := nlh.sets["mt_sub-11223344_6"]; ok {
		t.Error("mt_sub-11223344_6 was not destroyed")
	}
	if _, ok := nlh.sets["mt_foreign_4"]; !ok {
		t.Error("mt_foreign_4 should not be destroyed")
	}
	if _, ok := nlh.sets["other_11223344_4"]; !ok {
		t.Error("other_11223344_4 should not be destroyed")
	}

	nlh.ipsetListAllErr = errors.New("listall fail")
	if err := nh.CleanIPSets(); err == nil {
		t.Fatal("expected CleanIPSets list error")
	}
	nlh.ipsetListAllErr = nil
	nlh.sets["mt_aabbccdd-0_4"] = nil
	nlh.ipsetDestroyErr = func(string) error { return errors.New("in use") }
	if err := nh.CleanIPSets(); err == nil {
		t.Fatal("expected CleanIPSets destroy error")
	}
}

func TestCleanIPRulesMockNetlink(t *testing.T) {
	nh, nlh, _, _, _ := newMockHelper(t, true, true)
	_, anyV4, _ := net.ParseCIDR("0.0.0.0/0")
	_, anyV6, _ := net.ParseCIDR("::/0")

	// Table 1000: ours (IPv4+IPv6 fwmark + FakeIP reply rule + blackhole + dev route).
	// Table 1001: foreign (no blackhole default route).
	// Table 500: below StartIdx (1000) -> untouched.
	nlh.rules = []netlink.Rule{
		{Mark: 0, Table: 254, Family: nl.FAMILY_V4},
		{Mark: 500, Table: 500, Family: nl.FAMILY_V4},
		{Mark: 1000, Table: 1000, Family: nl.FAMILY_V4},
		{Mark: 1000, Table: 1000, Family: nl.FAMILY_V6},
		{Mark: 1000, Table: unix.RT_TABLE_MAIN, IifName: "wg0", SuppressPrefixlen: 0, Family: nl.FAMILY_V4},
		{Mark: 1001, Table: 1001, Family: nl.FAMILY_V4},
		{Mark: 1001, Table: unix.RT_TABLE_MAIN, IifName: "eth1", SuppressPrefixlen: 0, Family: nl.FAMILY_V4},
	}
	nlh.routes = []netlink.Route{
		{Table: 1000, Priority: blackholeRouteMetric, Type: unix.RTN_BLACKHOLE, Dst: anyV4, Family: nl.FAMILY_V4},
		{Table: 1000, Priority: deviceRouteMetric, Type: unix.RTN_UNICAST, LinkIndex: 7, Dst: anyV4, Family: nl.FAMILY_V4},
		{Table: 1000, Priority: blackholeRouteMetric, Type: unix.RTN_BLACKHOLE, Dst: anyV6, Family: nl.FAMILY_V6},
		{Table: 1001, Priority: deviceRouteMetric, Type: unix.RTN_UNICAST, LinkIndex: 8, Dst: anyV4, Family: nl.FAMILY_V4},
	}

	if err := nh.CleanIPRules(); err != nil {
		t.Fatalf("CleanIPRules: %v", err)
	}
	for _, r := range nlh.rules {
		if r.Mark == 1000 {
			t.Errorf("stale rule for mark 1000 survived: %+v", r)
		}
	}
	if len(nlh.rules) != 4 {
		t.Errorf("remaining rules = %+v, want 4 foreign rules", nlh.rules)
	}
	if len(nlh.routes) != 1 || nlh.routes[0].Table != 1001 {
		t.Errorf("remaining routes = %+v, want only table 1001", nlh.routes)
	}

	// Error paths: RuleList, RouteListFiltered, RuleDel, RouteDel.
	nlh.ruleListErr = errors.New("rule list fail")
	if err := nh.CleanIPRules(); err == nil {
		t.Fatal("expected RuleList error")
	}
	nlh.ruleListErr = nil

	nlh.rules = []netlink.Rule{
		{Mark: 1002, Table: 1002, Family: nl.FAMILY_V4},
		{Mark: 1002, Table: unix.RT_TABLE_MAIN, IifName: "wg0", Family: nl.FAMILY_V4},
		{Mark: 1003, Table: 1003, Family: nl.FAMILY_V4},
	}
	nlh.routes = []netlink.Route{
		{Table: 1002, Priority: blackholeRouteMetric, Type: unix.RTN_BLACKHOLE, Dst: anyV4, Family: nl.FAMILY_V4},
	}
	nlh.routeListErr = func(_ int, f *netlink.Route) error {
		if f != nil && f.Table == 1003 {
			return errors.New("route list fail")
		}
		return nil
	}
	nlh.ruleDelErr = func(*netlink.Rule) error { return unix.EPERM }
	nlh.routeDelErr = func(*netlink.Route) error { return unix.EPERM }
	if err := nh.CleanIPRules(); err == nil {
		t.Fatal("expected joined cleanup errors")
	}
}

func TestIPSetNetlinkSendAndAckMock(t *testing.T) {
	origSend, origRecv := nlSendto, nlRecvfrom
	t.Cleanup(func() {
		nlSendto, nlRecvfrom = origSend, origRecv
	})

	makeAck := func(seq, pid uint32, errno int32) []byte {
		b := make([]byte, 20)
		binary.NativeEndian.PutUint32(b[0:4], 20)
		binary.NativeEndian.PutUint16(b[4:6], unix.NLMSG_ERROR)
		binary.NativeEndian.PutUint32(b[8:12], seq)
		binary.NativeEndian.PutUint32(b[12:16], pid)
		binary.NativeEndian.PutUint32(b[16:20], uint32(errno))
		return b
	}

	s := &ipsetNetlink{fd: 42, pid: 777, reqBuf: make([]byte, 0, ipsetReqInitCap)}

	// EINTR on send & recv, then stray seq packet, then OK ack.
	sendCalls, recvCalls := 0, 0
	nlSendto = func(int, []byte, int, unix.Sockaddr) error {
		sendCalls++
		if sendCalls == 1 {
			return unix.EINTR
		}
		return nil
	}
	nlRecvfrom = func(_ int, p []byte, _ int) (int, unix.Sockaddr, error) {
		recvCalls++
		switch recvCalls {
		case 1:
			return 0, nil, unix.EINTR
		case 2:
			ack := makeAck(999, 777, 0) // wrong seq -> ignored, loops
			copy(p, ack)
			return len(ack), &unix.SockaddrNetlink{Pid: 0}, nil
		default:
			ack := makeAck(1, 777, 0)
			copy(p, ack)
			return len(ack), &unix.SockaddrNetlink{Pid: 0}, nil
		}
	}
	if err := s.addSingle("mt_x_4", nl.IPSET_ATTR_IPADDR_IPV4, []byte{1, 2, 3, 4}, 0, 60); err != nil {
		t.Fatalf("addSingle: %v", err)
	}
	if sendCalls != 2 || recvCalls != 3 {
		t.Fatalf("sendCalls=%d recvCalls=%d, want 2 and 3", sendCalls, recvCalls)
	}

	// Batch add returning IPSET error.
	nlSendto = func(int, []byte, int, unix.Sockaddr) error { return nil }
	nlRecvfrom = func(_ int, p []byte, _ int) (int, unix.Sockaddr, error) {
		ack := makeAck(2, 777, -int32(nl.IPSET_ERR_TYPE_SPECIFIC))
		copy(p, ack)
		return len(ack), &unix.SockaddrNetlink{Pid: 0}, nil
	}
	err := s.addBatch("mt_x_4", nl.IPSET_ATTR_IPADDR_IPV4, []ipsetBatchEntry{{ip: []byte{1, 2, 3, 4}, timeout: 30}})
	if !errors.Is(err, ipsetErrHashFull) {
		t.Fatalf("addBatch err = %v, want ipsetErrHashFull", err)
	}

	// Error cases: send error, recv error, n==0, unexpected sender pid.
	nlSendto = func(int, []byte, int, unix.Sockaddr) error { return unix.EPIPE }
	if err := s.sendAndAckLocked([]byte{1}, 3); !errors.Is(err, unix.EPIPE) {
		t.Fatalf("send error = %v", err)
	}
	nlSendto = func(int, []byte, int, unix.Sockaddr) error { return nil }
	nlRecvfrom = func(int, []byte, int) (int, unix.Sockaddr, error) { return 0, nil, unix.EAGAIN }
	if err := s.sendAndAckLocked([]byte{1}, 3); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("recv error = %v", err)
	}
	nlRecvfrom = func(int, []byte, int) (int, unix.Sockaddr, error) { return 0, &unix.SockaddrNetlink{Pid: 0}, nil }
	if err := s.sendAndAckLocked([]byte{1}, 3); err == nil {
		t.Fatal("expected empty netlink response error")
	}
	nlRecvfrom = func(_ int, p []byte, _ int) (int, unix.Sockaddr, error) {
		copy(p, makeAck(3, 777, 0))
		return 20, &unix.SockaddrNetlink{Pid: 123}, nil
	}
	if err := s.sendAndAckLocked([]byte{1}, 3); err == nil {
		t.Fatal("expected unexpected sender error")
	}
}

func TestRouterWithNetlinkAdaptersAndRollback(t *testing.T) {
	nh, nlh, _, _, _ := newMockHelper(t, true, false)
	nlh.links["wg0"] = &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 2, Name: "wg0", Flags: net.FlagUp | net.FlagPointToPoint}}

	rt := nh.Router("ROUTING")
	if err := rt.Enable(); err != nil {
		t.Fatalf("Router.Enable: %v", err)
	}
	// Prepare & Commit through real netlinkSet / netlinkLink adapters.
	routes, err := rt.Prepare([]RouteSpec{{Name: "aabbccdd", Interface: "wg0", DSCPMask: 1 << 26}}, nil)
	if err != nil || len(routes) != 1 || routes[0] == nil {
		t.Fatalf("Prepare: routes=%v err=%v", routes, err)
	}
	if err := rt.Commit(routes); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	// Refill -> exercises netlinkSet.swap.
	routes2, err := rt.Prepare([]RouteSpec{{Name: "aabbccdd", Interface: "wg0", DSCPMask: 1 << 26}}, map[string]bool{"aabbccdd": true})
	if err != nil || len(routes2) != 1 {
		t.Fatalf("Prepare refill: %v", err)
	}
	if err := rt.Commit(routes2); err != nil {
		t.Fatalf("Commit refill: %v", err)
	}
	// Hooks & Refresh through netlinkLink adapter.
	if err := rt.LinkUpHook(netlink.LinkUpdate{Link: nlh.links["wg0"]}); err != nil {
		t.Fatal(err)
	}
	if err := rt.AddrChangeHook("wg0", netlink.AddrUpdate{LinkIndex: 2}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Refresh(); err != nil {
		t.Fatal(err)
	}
	if err := rt.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Disable(); err != nil {
		t.Fatal(err)
	}

	// RouteError.Unwrap
	inner := errors.New("boom")
	re := &RouteError{Name: "r", Err: inner}
	if !errors.Is(re, inner) {
		t.Error("RouteError.Unwrap did not match inner error")
	}

	// Prepare rollback when commitIPTables fails after bringUp.
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	for _, tc := range [][2]string{{"filter", "FORWARD"}, {"mangle", "PREROUTING"}, {"nat", "POSTROUTING"}} {
		_ = ipt.RegisterChainPatch(tc[0], tc[1])
	}
	nh2 := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt, StartIdx: 1000, nlHandle: nlh}
	rt2 := nh2.Router("ROUTING")
	if err := rt2.Enable(); err != nil {
		t.Fatal(err)
	}
	exec.fail = true
	got, err := rt2.Prepare([]RouteSpec{{Name: "11223344", Interface: "wg0"}}, nil)
	if err == nil || got[0] != nil {
		t.Fatalf("expected Prepare rollback on commit failure: got=%v err=%v", got, err)
	}
	exec.fail = false
	_ = rt2.Disable()

	// Enable rollback when hook fails.
	exec.fail = true
	if err := rt2.Enable(); err == nil {
		t.Fatal("expected Router.Enable hook failure")
	}
	exec.fail = false
}

func TestDSCPModulePathsAndDNSQueueCommitFallback(t *testing.T) {
	paths := dscpModulePaths("5.15.0")
	if len(paths) != 2 || paths[0] != filepath.Join("/lib/modules", "5.15.0", "xt_dscp.ko") {
		t.Fatalf("dscpModulePaths = %v", paths)
	}
	// Calling ensureDSCPModule is safe in test environment.
	ensureDSCPModule()

	// DNSQueue.SetPolicy fallback when conntrack is absent in commitChain.
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(noConntrack{fake})
	_ = ipt.RegisterChainPatch("mangle", "POSTROUTING")
	q := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).DNSQueue("DNSQ", 3553)
	if err := q.Enable(); err != nil {
		t.Fatalf("Enable without conntrack: %v", err)
	}
	if err := q.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err != nil {
		t.Fatalf("SetPolicy without conntrack: %v", err)
	}
	if rules := fake.GetRules("mangle", "MT_DNSQ"); len(rules) != 3 {
		t.Fatalf("rules after SetPolicy fallback = %v, want 3", rules)
	}
	// PolicyTrafficNone commit failure in commitChain does not fallback.
	ipt2, exec2 := newCountingIPTables(t, iptables.ProtocolIPv4)
	_ = ipt2.RegisterChainPatch("mangle", "POSTROUTING")
	q2 := (&Helper{ChainPrefix: "MT_", IPTables4: ipt2}).DNSQueue("DNSQ", 3553)
	if err := q2.Enable(); err != nil {
		t.Fatal(err)
	}
	exec2.fail = true
	if err := q2.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err == nil {
		t.Fatal("expected PolicyTrafficNone commitChain error")
	}
}

type mockErrRouteSet struct {
	*fakeSet
	failDisable bool
	swapCalls   int
	failSwapAt  int
}

func (s *mockErrRouteSet) disable() error {
	if s.failDisable {
		return errors.New("set disable failed")
	}
	return s.fakeSet.disable()
}

func (s *mockErrRouteSet) swap(other routeSet) error {
	s.swapCalls++
	if s.failSwapAt > 0 && s.swapCalls >= s.failSwapAt {
		return errors.New("swap back failed")
	}
	return nil
}

type mockErrRouteLink struct {
	*fakeLink
	failGuard   bool
	failRefresh bool
}

func (l *mockErrRouteLink) setRouteGuard(bool) error {
	if l.failGuard {
		return errors.New("route guard failed")
	}
	return nil
}

func (l *mockErrRouteLink) refresh() error {
	if l.failRefresh {
		return errors.New("refresh failed")
	}
	return nil
}

type saveFailExec struct {
	*iptables.FakeIPTables
	failSave    bool
	failRestore bool
}

func (e *saveFailExec) Save() ([]byte, error) {
	if e.failSave {
		return nil, errors.New("save failed")
	}
	return e.FakeIPTables.Save()
}

func (e *saveFailExec) Restore(data []byte) error {
	if e.failRestore {
		return errors.New("restore failed")
	}
	return e.FakeIPTables.Restore(data)
}

func TestRouterEdgeAndRollbackPaths(t *testing.T) {
	// 1. Enable idempotent, Disable idempotent, SetPolicy while disabled.
	nh, nlh, _, _, _ := newMockHelper(t, true, true)
	nh.rawOut[0] = true
	_ = nh.IPTables4.RegisterChainPatch("raw_out", "POSTROUTING")
	nlh.links["wg0"] = &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 2, Name: "wg0", Flags: net.FlagUp | net.FlagPointToPoint}}

	rt := nh.Router("ROUTING")
	rt.localAddrs = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.IPv4(192, 168, 1, 1), Mask: net.CIDRMask(24, 32)}}, nil
	}
	if err := rt.Disable(); err != nil {
		t.Fatalf("Disable while disabled: %v", err)
	}
	if err := rt.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0x100}); err != nil {
		t.Fatalf("SetPolicy while disabled: %v", err)
	}
	if err := rt.Enable(); err != nil {
		t.Fatalf("Enable with policy + raw_out: %v", err)
	}
	if err := rt.Enable(); err != nil {
		t.Fatalf("second Enable: %v", err)
	}

	// Prepare + Commit with real netlinkLink and raw_out enabled exercises netlinkLink.routeIface/routeIPSet
	// and buildRawOutRules PolicyTrafficExclude branch.
	routes, err := rt.Prepare([]RouteSpec{{Name: "aabbccdd", Interface: "wg0"}}, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := rt.Commit(routes); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// RefreshPolicy with PolicyTrafficOff skips IPv6 family where HasRawOut(v6)==false.
	if err := rt.SetPolicy(PolicyScope{Mode: PolicyTrafficOff}); err != nil {
		t.Fatalf("SetPolicy off: %v", err)
	}
	if err := rt.RefreshPolicy(); err != nil {
		t.Fatalf("RefreshPolicy: %v", err)
	}

	// Stage refill without committing -> active and prepared share the same link -> Refresh deduplicates via seen[route.link].
	if _, err := rt.Prepare([]RouteSpec{{Name: "aabbccdd", Interface: "wg0"}}, map[string]bool{"aabbccdd": true}); err != nil {
		t.Fatalf("Prepare refill: %v", err)
	}
	if err := rt.Refresh(); err != nil {
		t.Fatalf("Refresh with shared link: %v", err)
	}
	if err := rt.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}

	// 2. Enable fails in dispatch(nil) when localAddrs errors -> rolls back enabled + unhooks.
	rt.localAddrs = func() ([]net.Addr, error) { return nil, errors.New("addr list fail") }
	if err := rt.Enable(); err == nil || rt.enabled {
		t.Fatalf("expected Enable dispatch rollback: err=%v enabled=%v", err, rt.enabled)
	}
	rt.localAddrs = func() ([]net.Addr, error) { return nil, nil }

	// 3. Prepare errors (set.enable in bringUp & stage, link.setRouteGuard in bringUp), SetPolicy guard error,
	// Commit restore + unswap error, release commitIPTables & route.disable errors, eachLink fn error.
	sfe2 := &saveFailExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4)}
	ipt := iptables.NewIPTables(sfe2)
	for _, hook := range routerHooks {
		_ = ipt.RegisterChainPatch(hook.table, hook.chain)
	}
	nh2 := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt}
	rt2 := nh2.Router("ROUTING")
	failSetEnable := true
	failGuard := false
	failRefresh := false
	failDisable := false
	failSwapAt := 0
	var lastLink *mockErrRouteLink
	rt2.newSet = func(name string) routeSet {
		fs := newFakeSet(name)
		fs.failEnable = failSetEnable
		return &mockErrRouteSet{fakeSet: fs, failDisable: failDisable, failSwapAt: failSwapAt}
	}
	rt2.newLink = func(name, iface string) routeLink {
		lastLink = &mockErrRouteLink{
			fakeLink:    &fakeLink{chain: "MT_" + name, iface: iface},
			failGuard:   failGuard,
			failRefresh: failRefresh,
		}
		return lastLink
	}
	if err := rt2.Enable(); err != nil {
		t.Fatal(err)
	}

	// bringUp set.enable failure
	if got, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}}, nil); err == nil || got[0] != nil {
		t.Fatalf("expected bringUp set.enable error: got=%v err=%v", got, err)
	}
	// bringUp setRouteGuard failure
	failSetEnable = false
	failGuard = true
	if got, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}}, nil); err == nil || got[0] != nil {
		t.Fatalf("expected bringUp setRouteGuard error: got=%v err=%v", got, err)
	}
	// Normal bringUp + Commit
	failGuard = false
	r1, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt2.Commit(r1); err != nil {
		t.Fatal(err)
	}

	// eachLink error propagation (Refresh) & SetPolicy setRouteGuard error.
	lastLink.failRefresh = true
	if err := rt2.Refresh(); err == nil {
		t.Fatal("expected Refresh error")
	}
	lastLink.failRefresh = false
	lastLink.failGuard = true
	if err := rt2.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err == nil {
		t.Fatal("expected SetPolicy setRouteGuard error")
	}
	lastLink.failGuard = false
	if err := rt2.SetPolicy(PolicyScope{Mode: PolicyTrafficOff}); err != nil {
		t.Fatal(err)
	}

	// stage set.enable failure
	failSetEnable = true
	if got, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}}, map[string]bool{"a": true}); err == nil || got[0] != nil {
		t.Fatalf("expected stage set.enable error: got=%v err=%v", got, err)
	}
	failSetEnable = false

	// Commit dispatch failure -> restore failure + unswap failure.
	failSwapAt = 2 // 1st swap succeeds, 2nd (unswap) fails
	r2, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}}, map[string]bool{"a": true})
	if err != nil {
		t.Fatal(err)
	}
	// Also add a second route so dispatch(r2) actually runs iptables commit (different chain list).
	r2b, err := rt2.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}, {Name: "b", Interface: "wg0"}}, map[string]bool{"a": true})
	if err != nil {
		t.Fatal(err)
	}
	_ = r2
	sfe2.failSave = true
	if err := rt2.Commit(r2b); err == nil || !strings.Contains(err.Error(), "failed to restore dispatcher") || !strings.Contains(err.Error(), "failed to swap ipset back") {
		t.Fatalf("Commit rollback err = %v", err)
	}

	// Disable with failing iptables commit & failing route.disable logs errors and finishes.
	r1[0].routeSet.(*mockErrRouteSet).failDisable = true
	if err := rt2.Disable(); err == nil {
		t.Fatal("expected Disable unhook commit error")
	}
	sfe2.failSave = false

	// 4. hook/unhook missing chain patch errors (routerHooks + raw_out).
	bare := iptables.NewIPTables(iptables.NewFakeIPTables(iptables.ProtocolIPv4))
	rtBare := (&Helper{ChainPrefix: "MT_", IPTables4: bare, rawOut: [2]bool{true, false}}).Router("ROUTING")
	if err := rtBare.hook(bare); err == nil {
		t.Fatal("expected hook Append error on unpatched chain")
	}
	if err := rtBare.unhook(bare); err == nil {
		t.Fatal("expected unhook Delete error on unpatched chain")
	}
	for _, hook := range routerHooks {
		_ = bare.RegisterChainPatch(hook.table, hook.chain)
	}
	if err := rtBare.hook(bare); err == nil || !strings.Contains(err.Error(), "raw_out POSTROUTING") {
		t.Fatalf("expected raw_out hook error, got %v", err)
	}
	if err := rtBare.unhook(bare); err == nil || !strings.Contains(err.Error(), "raw_out POSTROUTING") {
		t.Fatalf("expected raw_out unhook error, got %v", err)
	}
}

func TestIPSetNetfilterAndPolicyEdgeCases(t *testing.T) {
	// ipsetSeen.isFresh and record edge cases.
	var seen ipsetSeen[IPv4Subnet]
	sub := IPv4Subnet{Address: [4]byte{1, 2, 3, 4}}
	seen.entries = map[IPv4Subnet]int64{sub: ipsetPermanent}
	seen.nextPruneAt = 1
	if seen.isFresh(sub, 60, 100) {
		t.Error("permanent entry should not be fresh for timed ttl")
	}
	seen.entries[sub] = 50
	if seen.isFresh(sub, 60, 100) {
		t.Error("expired entry should not be fresh")
	}
	seen.entries[sub] = 200
	if seen.isFresh(sub, 1, 100) {
		t.Error("ttl=1 (window=0) should not be fresh")
	}
	seen.record(IPv4Subnet{Address: [4]byte{5, 6, 7, 8}}, 60, 100)
	if seen.nextPruneAt < ipsetCachePruneAt {
		t.Errorf("nextPruneAt = %d, want >= %d", seen.nextPruneAt, ipsetCachePruneAt)
	}

	// AddIPv6Batch multi-entry, AddIPv4Subnets/AddIPv6Subnets disabled/empty/family-off,
	// batch fallback seen.record, ipsetCreate v4 error, Swap when disabled.
	nh, nlh, adder, _, _ := newMockHelper(t, true, true)
	set := nh.IPSet("11223344-0")
	if err := set.Enable(); err != nil {
		t.Fatal(err)
	}
	if err := set.AddIPv6Batch([]IPv6Entry{
		{Subnet: IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 1}}, Timeout: 60},
		{Subnet: IPv6Subnet{Address: [16]byte{0x20, 0x01, 15: 2}}, Timeout: 60},
	}); err != nil {
		t.Fatalf("AddIPv6Batch(2): %v", err)
	}
	if err := set.AddIPv4Subnets(nil); err != nil {
		t.Fatal(err)
	}
	// Batch fallback with one success exercises seen.record in fallback loop.
	adder.batchErr = func(string, []ipsetBatchEntry) error { return errors.New("no batch") }
	if err := set.AddIPv4Subnets(map[IPv4Subnet]IPSetTimeout{{Address: [4]byte{192, 0, 2, 9}}: nil}); err != nil {
		t.Fatalf("AddIPv4Subnets fallback: %v", err)
	}
	adder.batchErr = nil

	v4OnlySet := &IPSet{nh: nh, ipsetName: "mt_v4", ipv4: true}
	if err := v4OnlySet.AddIPv6Subnets(map[IPv6Subnet]IPSetTimeout{{Address: [16]byte{1}}: nil}); err != nil {
		t.Fatal(err)
	}
	v6OnlySet := &IPSet{nh: nh, ipsetName: "mt_v6", ipv6: true}
	if err := v6OnlySet.AddIPv4Subnets(map[IPv4Subnet]IPSetTimeout{{Address: [4]byte{1}}: nil}); err != nil {
		t.Fatal(err)
	}
	if err := set.Swap(v4OnlySet); err == nil {
		t.Fatal("expected Swap error when other is disabled")
	}

	nlh.ipsetCreateErr = func(name string) error {
		if strings.HasSuffix(name, "_4") {
			return errors.New("v4 create fail")
		}
		return nil
	}
	sErr := nh.IPSet("deadbeef-0")
	if err := sErr.Enable(); err == nil {
		t.Fatal("expected v4 create error")
	}
	nlh.ipsetCreateErr = nil

	// Nil Helper safe defaults.
	var nilNH *Helper
	nlDef, relNL := nilNH.nl()
	relNL()
	if nlDef == nil {
		t.Error("nil Helper.nl() returned nil")
	}
	if sender, relS := nilNH.ipsetSender(); sender != nil {
		relS()
		t.Error("nil Helper.ipsetSender() should return nil")
	} else {
		relS()
	}

	// parseNetlinkAck break when aligned next > len(buf) (17-byte msg -> aligned 20 > 17).
	unaligned := make([]byte, 17)
	binary.NativeEndian.PutUint32(unaligned[0:4], 17)
	binary.NativeEndian.PutUint16(unaligned[4:6], unix.NLMSG_NOOP)
	if done, err := parseNetlinkAck(unaligned, 1, 1); done || err != nil {
		t.Fatalf("parseNetlinkAck unaligned = (%v, %v)", done, err)
	}

	// policyMarkRule and localAddrCIDRs edge cases.
	if r, ok := policyMarkRule(PolicyScope{Mode: PolicyTrafficNone}, false); !ok || len(r) != 2 || r[1] != "RETURN" {
		t.Fatalf("PolicyTrafficNone rule = (%v, %v)", r, ok)
	}
	if r, ok := policyMarkRule(PolicyScope{Mode: PolicyTrafficMode(99)}, false); !ok || len(r) != 2 || r[1] != "RETURN" {
		t.Fatalf("unknown policy mode rule = (%v, %v)", r, ok)
	}
	cidrs, err := localAddrCIDRs(iptables.ProtocolIPv4, func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPAddr{IP: net.IPv4(10, 0, 0, 1)},
			&net.IPAddr{IP: []byte{1, 2}}, // invalid IP slice
			&net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 80}, // non-IPNet/IPAddr
		}, nil
	})
	if err != nil || !slices.Equal(cidrs, []string{"10.0.0.1/32"}) {
		t.Fatalf("localAddrCIDRs = (%v, %v)", cidrs, err)
	}

	// IPSetToLink.getGwFromIface error path.
	eth := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 6, Name: "eth6", Flags: net.FlagUp}}
	nlh.links["eth6"] = eth
	l := nh.IPSetToLink("gw-0", "eth6", "mt_gw-0")
	nlh.routeListErr = func(int, *netlink.Route) error { return errors.New("route list boom") }
	if _, err := l.getGwFromIface(nlh, eth, nl.FAMILY_V4); err == nil {
		t.Fatal("expected getGwFromIface error")
	}
	nlh.routeListErr = nil

	// Unpatched iptables error paths in DNSQueue, PortRemap, FakeNAT, CleanIPTables.
	sfe := &saveFailExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4)}
	bareIPT := iptables.NewIPTables(sfe)
	nhBare := &Helper{ChainPrefix: "MT_", IPTables4: bareIPT}

	q := nhBare.DNSQueue("DNSQ", 3553)
	if err := q.Enable(); err == nil {
		t.Fatal("expected DNSQueue.Enable Append error")
	}
	q.enabled = true
	q.hasSubchain = true
	sfe.failRestore = true
	if err := q.Disable(); err == nil {
		t.Fatal("expected DNSQueue.Disable unpatched + commit error")
	}
	sfe.failRestore = false

	pr := nhBare.PortRemap("DNSOR", 53, 3553, nil)
	if err := pr.Enable(); err == nil {
		t.Fatal("expected PortRemap.Enable Insert error")
	}
	pr.enabled.Store(true)
	sfe.failRestore = true
	if err := pr.Disable(); err == nil {
		t.Fatal("expected PortRemap.Disable unpatched + commit error")
	}
	sfe.failRestore = false

	fn := nhBare.FakeNAT("FAKEIP", []netip.Prefix{netip.MustParsePrefix("198.18.0.0/16")})
	if err := fn.Enable(); err == nil {
		t.Fatal("expected FakeNAT.Enable Insert error")
	}
	// FakeNAT.Add error when AppendLive fails.
	_ = bareIPT.RegisterChainPatch("nat", "PREROUTING")
	_ = bareIPT.RegisterChainPatch("nat", "OUTPUT")
	if err := fn.Enable(); err != nil {
		t.Fatalf("FakeNAT.Enable: %v", err)
	}
	sfe.failRestore = true
	if err := fn.Add([]NATMapping{{Fake: netip.MustParseAddr("198.18.0.1"), Real: netip.MustParseAddr("1.1.1.1")}}); err == nil {
		t.Fatal("expected FakeNAT.Add error")
	}
	sfe.failRestore = false

	// CleanIPTables Save error.
	sfe.failSave = true
	if err := nhBare.CleanIPTables(); err == nil {
		t.Fatal("expected CleanIPTables Save error")
	}
}
