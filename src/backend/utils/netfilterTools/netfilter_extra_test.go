//go:build testing

package netfilterTools

import (
	"errors"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
)

func TestCleanIPTables(t *testing.T) {
	// Empty ChainPrefix is refused.
	if err := (&Helper{}).CleanIPTables(); err == nil {
		t.Fatal("CleanIPTables with empty prefix succeeded")
	}

	fake4 := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	fake4.SetInitialRules("filter", "FORWARD", [][]string{
		{"-j", "FOREIGN"},
		{"-j", "MT_ROUTING"},
	})
	fake4.SetInitialRules("filter", "MT_ROUTING", [][]string{{"-j", "MT_g1"}})
	fake4.SetInitialRules("filter", "MT_g1", [][]string{{"-j", "ACCEPT"}})
	fake4.SetInitialRules("filter", "OTHER_CHAIN", [][]string{{"-j", "DROP"}})
	// Unregistered built-in chain referencing MT_ chain must be auto-registered as patch and cleaned.
	fake4.SetInitialRules("nat", "PREROUTING", [][]string{
		{"-j", "MT_DNSOR"},
		{"-j", "KEEP_ME"},
	})
	fake4.SetInitialRules("nat", "MT_DNSOR", [][]string{{"-j", "RETURN"}})

	ipt4 := iptables.NewIPTables(fake4)
	_ = ipt4.RegisterChainPatch("filter", "FORWARD")
	nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt4}

	if err := nh.CleanIPTables(); err != nil {
		t.Fatalf("CleanIPTables: %v", err)
	}
	if fake4.ChainExists("filter", "MT_ROUTING") || fake4.ChainExists("filter", "MT_g1") || fake4.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_* chains were not removed")
	}
	if !fake4.ChainExists("filter", "OTHER_CHAIN") {
		t.Error("foreign chain was deleted")
	}
	if got := fake4.GetRules("filter", "FORWARD"); !reflect.DeepEqual(got, [][]string{{"-j", "FOREIGN"}}) {
		t.Errorf("FORWARD = %v, want [[-j FOREIGN]]", got)
	}
	if got := fake4.GetRules("nat", "PREROUTING"); !reflect.DeepEqual(got, [][]string{{"-j", "KEEP_ME"}}) {
		t.Errorf("nat PREROUTING = %v, want [[-j KEEP_ME]]", got)
	}
}

func TestPortRemapLifecycleAndPolicy(t *testing.T) {
	ipt4, exec4 := newCountingIPTables(t, iptables.ProtocolIPv4)
	ipt6, exec6 := newCountingIPTables(t, iptables.ProtocolIPv6)
	_ = ipt4.RegisterChainPatch("nat", "PREROUTING")
	_ = ipt6.RegisterChainPatch("nat", "PREROUTING")

	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt4, IPTables6: ipt6}
	addrs := []netlink.Addr{
		{IPNet: &net.IPNet{IP: net.IPv4(192, 168, 1, 1), Mask: net.CIDRMask(24, 32)}},
		{IPNet: &net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)}},
	}
	pr := nh.PortRemap("DNSOR", 53, 3553, addrs)

	// SetPolicy before Enable stores scope without touching iptables.
	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err != nil {
		t.Fatal(err)
	}
	if err := pr.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	// Double Enable is a no-op.
	if err := pr.Enable(); err != nil {
		t.Fatalf("second Enable: %v", err)
	}
	r4 := exec4.GetRules("nat", "MT_DNSOR")
	r6 := exec6.GetRules("nat", "MT_DNSOR")
	if len(r4) != 3 || len(r6) != 3 {
		t.Fatalf("rules len = (%d, %d), want (3, 3)", len(r4), len(r6))
	}

	// Same SetPolicy is a no-op.
	before := exec4.restores
	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err != nil || exec4.restores != before {
		t.Fatalf("unchanged SetPolicy caused restore (%v, delta=%d)", err, exec4.restores-before)
	}

	// PolicyTrafficNone closes chain with RETURN.
	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err != nil {
		t.Fatal(err)
	}
	if got := exec4.GetRules("nat", "MT_DNSOR"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("PolicyTrafficNone rules = %v", got)
	}

	// Commit error during SetPolicy leaves policyApplied=false so retry works.
	exec4.fail = true
	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0x200}); err == nil {
		t.Fatal("expected SetPolicy commit error")
	}
	exec4.fail = false
	if err := pr.SetPolicy(PolicyScope{Mode: PolicyTrafficExclude, Mark: 0x200}); err != nil {
		t.Fatalf("SetPolicy retry failed: %v", err)
	}

	// Disable cleans up both families and is idempotent.
	if err := pr.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if err := pr.Disable(); err != nil {
		t.Fatalf("second Disable: %v", err)
	}
	if exec4.ChainExists("nat", "MT_DNSOR") || exec6.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_DNSOR still exists after Disable")
	}

	// Enable rollback when IPv6 fails.
	exec6.fail = true
	if err := pr.Enable(); err == nil {
		t.Fatal("expected Enable error when IPv6 fails")
	}
	if exec4.ChainExists("nat", "MT_DNSOR") {
		t.Error("IPv4 chain not rolled back after IPv6 Enable failure")
	}
}

func TestDNSQueueRouteMarksAndSubchain(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	_ = ipt.RegisterChainPatch("mangle", "POSTROUTING")
	q := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).DNSQueue("DNSQ", 3553)

	// Normalize route marks: zeros dropped, sorted, deduped.
	if got := normalizeRouteMarks([]uint32{0, 5, 2, 5, 0}); !slices.Equal(got, []uint32{2, 5}) {
		t.Fatalf("normalizeRouteMarks = %v", got)
	}
	if got := normalizeRouteMarks([]uint32{0, 0}); got != nil {
		t.Fatalf("normalizeRouteMarks(zeros) = %v, want nil", got)
	}

	// SetPolicy + SetRouteMarks before Enable, then Enable creates subchain MT_DNSQ_Q.
	_ = q.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100})
	_ = q.SetRouteMarks([]uint32{0x4d616769, 0x4d61676a})
	if err := q.Enable(); err != nil {
		t.Fatalf("Enable with subchain: %v", err)
	}
	if err := q.Enable(); err != nil { // idempotent
		t.Fatal(err)
	}
	if !exec.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Fatal("MT_DNSQ_Q subchain not created")
	}
	if got := exec.GetRules("mangle", "MT_DNSQ"); len(got) != 3 {
		t.Fatalf("MT_DNSQ dispatch rules = %v, want 3 (-g MT_DNSQ_Q)", got)
	}

	// Same SetRouteMarks is a no-op.
	before := exec.restores
	if err := q.SetRouteMarks([]uint32{0x4d61676a, 0x4d616769}); err != nil || exec.restores != before {
		t.Fatalf("unchanged SetRouteMarks caused restore: err=%v delta=%d", err, exec.restores-before)
	}

	// Clearing route marks collapses subchain MT_DNSQ_Q.
	if err := q.SetRouteMarks(nil); err != nil {
		t.Fatalf("clear route marks: %v", err)
	}
	if exec.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Error("MT_DNSQ_Q subchain was not removed")
	}

	// Re-add route marks and Disable removes both chains.
	if err := q.SetRouteMarks([]uint32{0x4d616769}); err != nil {
		t.Fatal(err)
	}
	if err := q.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if err := q.Disable(); err != nil { // idempotent
		t.Fatal(err)
	}
	if exec.ChainExists("mangle", "MT_DNSQ") || exec.ChainExists("mangle", "MT_DNSQ_Q") {
		t.Error("DNSQueue chains left after Disable")
	}

	// PolicyTrafficNone failure does not fallback.
	_ = q.SetPolicy(PolicyScope{Mode: PolicyTrafficNone})
	exec.fail = true
	if err := q.Enable(); err == nil {
		t.Fatal("expected Enable error in PolicyTrafficNone")
	}
}

func TestRouterMarksRefreshHooksAndErrors(t *testing.T) {
	kr := newKernelRouter(t)
	var notified [][]uint32
	kr.OnMarksChanged(func(m []uint32) { notified = append(notified, m) })

	// Set up links with marks.
	kr.newLink = func(name, iface string) routeLink {
		l := &fakeLink{chain: "MT_" + name, iface: iface, mark: 0x4d616769}
		kr.links[name] = l
		return l
	}

	if _, err := kr.apply(t, RouteSpec{Name: "a", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}
	if marks := kr.ActiveMarks(); !slices.Equal(marks, []uint32{0x4d616769}) {
		t.Fatalf("ActiveMarks = %v", marks)
	}
	if len(notified) != 1 {
		t.Fatalf("OnMarksChanged called %d times, want 1", len(notified))
	}

	// Hooks & Refresh pass through cleanly.
	if err := kr.LinkUpHook(netlink.LinkUpdate{Link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "wg0"}}}); err != nil {
		t.Fatal(err)
	}
	if err := kr.AddrChangeHook("wg0", netlink.AddrUpdate{}); err != nil {
		t.Fatal(err)
	}
	if err := kr.Refresh(); err != nil {
		t.Fatal(err)
	}

	// RefreshPolicy: off -> no-op; active with unchanged addrs -> no-op; changed addrs -> re-dispatch; error -> err.
	if err := kr.RefreshPolicy(); err != nil {
		t.Fatal(err)
	}
	localIP := net.IPv4(192, 168, 1, 1)
	var localErr error
	kr.localAddrs = func() ([]net.Addr, error) {
		if localErr != nil {
			return nil, localErr
		}
		return []net.Addr{&net.IPNet{IP: localIP, Mask: net.CIDRMask(24, 32)}}, nil
	}
	if err := kr.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x100}); err != nil {
		t.Fatal(err)
	}
	if err := kr.RefreshPolicy(); err != nil {
		t.Fatal(err)
	}
	localIP = net.IPv4(192, 168, 2, 1)
	if err := kr.RefreshPolicy(); err != nil {
		t.Fatal(err)
	}
	localErr = errors.New("ifaces down")
	if err := kr.RefreshPolicy(); err == nil {
		t.Fatal("expected RefreshPolicy error")
	}
	localErr = nil
	if err := kr.SetPolicy(PolicyScope{Mode: PolicyTrafficNone}); err != nil {
		t.Fatal(err)
	}
	if err := kr.RefreshPolicy(); err != nil {
		t.Fatal(err)
	}

	// Commit rejects unknown route and duplicate route name.
	if err := kr.Commit([]*Route{{spec: RouteSpec{Name: "stranger"}}}); err == nil {
		t.Fatal("Commit accepted unknown route")
	}
	if err := kr.Commit([]*Route{kr.active[0], kr.active[0]}); err == nil {
		t.Fatal("Commit accepted duplicate route name")
	}

	// Disable notifies empty marks; Commit after Disable returns ErrRouterDisabled.
	if err := kr.Disable(); err != nil {
		t.Fatal(err)
	}
	if err := kr.Commit(nil); !errors.Is(err, ErrRouterDisabled) {
		t.Fatalf("Commit after Disable = %v", err)
	}
}

func TestFakeNATEdgeCasesAndIPSetToLinkIPTables(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	_ = ipt.RegisterChainPatch("nat", "PREROUTING")
	_ = ipt.RegisterChainPatch("nat", "OUTPUT")
	nh := &Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt, FakeIP: true}

	// FakeNAT errors when disabled & rollback on Enable failure.
	fn := nh.FakeNAT("FAKEIP", []netip.Prefix{netip.MustParsePrefix("198.19.0.0/16")})
	if err := fn.Add(nil); !errors.Is(err, ErrFakeNATDisabled) {
		t.Fatalf("Add disabled = %v", err)
	}
	if err := fn.Set(nil); !errors.Is(err, ErrFakeNATDisabled) {
		t.Fatalf("Set disabled = %v", err)
	}
	exec.fail = true
	if err := fn.Enable(); err == nil {
		t.Fatal("Enable with failing iptables succeeded")
	}
	exec.fail = false
	if err := fn.Enable(); err != nil {
		t.Fatal(err)
	}
	if err := fn.Enable(); err != nil { // idempotent
		t.Fatal(err)
	}
	exec.fail = true
	if err := fn.Set([]NATMapping{{Fake: netip.MustParseAddr("198.19.0.1"), Real: netip.MustParseAddr("93.184.216.34")}}); err == nil {
		t.Fatal("Set with failing iptables succeeded")
	}
	exec.fail = false
	if err := fn.Disable(); err != nil {
		t.Fatal(err)
	}
	if err := fn.Disable(); err != nil { // idempotent
		t.Fatal(err)
	}

	// IPSetToLink pure iptables methods + getters + SetRouteGuard.
	link := nh.IPSetToLink("g1-0", "wg0", "mt_g1-0")
	link.mark = 0x4d616769
	if link.ChainName() != "MT_g1-0" || link.Mark() != 0x4d616769 || link.IfaceName() != "wg0" ||
		link.IPSetName(iptables.ProtocolIPv4) != "mt_g1-0_4" || link.IPSetName(iptables.ProtocolIPv6) != "mt_g1-0_6" {
		t.Fatalf("IPSetToLink getters mismatch")
	}
	// SetRouteGuard before enabled stores flag cleanly.
	if err := link.SetRouteGuard(true); err != nil {
		t.Fatal(err)
	}
	if err := link.SetRouteGuard(true); err != nil { // no-op
		t.Fatal(err)
	}
	link.enabled.Store(true)
	if err := link.insertIPTablesRules(ipt); err != nil {
		t.Fatal(err)
	}
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	// With FakeIP + routeGuard: filter has connmarkGuard + ipset ACCEPT + mark ACCEPT = 3 rules.
	if got := exec.GetRules("filter", "MT_g1-0"); len(got) != 3 {
		t.Fatalf("filter MT_g1-0 = %v, want 3 rules", got)
	}
	if got := exec.GetRules("mangle", "MT_g1-0"); len(got) != 3 {
		t.Fatalf("mangle MT_g1-0 = %v, want 3 rules", got)
	}
	if got := exec.GetRules("nat", "MT_g1-0"); len(got) != 3 {
		t.Fatalf("nat MT_g1-0 = %v, want 3 rules", got)
	}
	// Toggle routeGuard off while enabled restages chains.
	if err := link.SetRouteGuard(false); err != nil {
		t.Fatal(err)
	}
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := exec.GetRules("filter", "MT_g1-0"); len(got) != 2 {
		t.Fatalf("filter MT_g1-0 without guard = %v, want 2 rules", got)
	}
	// Delete chains
	if err := link.deleteIPTablesRules(ipt); err != nil {
		t.Fatal(err)
	}
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if exec.ChainExists("filter", "MT_g1-0") || exec.ChainExists("mangle", "MT_g1-0") || exec.ChainExists("nat", "MT_g1-0") {
		t.Error("IPSetToLink chains not deleted")
	}
	// Blackhole interface produces empty filter/nat chains.
	bh := nh.IPSetToLink("bh-0", Blackhole, "mt_bh-0")
	bh.mark = 0x4d61676a
	if err := bh.insertIPTablesRules(ipt); err != nil {
		t.Fatal(err)
	}
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(exec.GetRules("filter", "MT_bh-0")) != 0 || len(exec.GetRules("nat", "MT_bh-0")) != 0 {
		t.Error("blackhole link should not add filter/nat rules")
	}
}
