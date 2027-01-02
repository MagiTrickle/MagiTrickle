//go:build testing

package magitrickle

import (
	"context"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"

	"github.com/vishvananda/netlink"
)

func newFakeHelper(t *testing.T) (*netfilterTools.Helper, *iptables.FakeIPTables) {
	t.Helper()
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
	for _, tc := range [][2]string{
		{"filter", "FORWARD"},
		{"mangle", "PREROUTING"},
		{"mangle", "POSTROUTING"},
		{"nat", "PREROUTING"},
		{"nat", "POSTROUTING"},
		{"nat", "OUTPUT"},
	} {
		_ = ipt.RegisterChainPatch(tc[0], tc[1])
	}
	return &netfilterTools.Helper{
		ChainPrefix: "MT_",
		IpsetPrefix: "mt_",
		IPTables4:   ipt,
	}, fake
}

func TestDNSInterceptionModes(t *testing.T) {
	restoreDelay := iptables.SetCommitRetryDelay(0)
	t.Cleanup(restoreDelay)

	nfh, fake := newFakeHelper(t)
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.Host = models.AppConfigDNSProxyServer{Address: "127.0.0.1", Port: 0}
	cfg.DNSProxy.Mode = models.DNSModeProxy
	cfg.DNSProxy.DisableRemap53 = false

	a := &App{nfHelper: nfh}
	a.config.Store(&cfg)

	addrs := []netlink.Addr{{IPNet: &net.IPNet{IP: net.IPv4(192, 168, 1, 1), Mask: net.CIDRMask(24, 32)}}}

	// 1. Proxy mode with PortRemap enabled
	ctx, cancel := context.WithCancel(context.Background())
	errChan := make(chan error, 4)
	stop, err := a.startDNSInterception(ctx, errChan, addrs)
	if err != nil {
		cancel()
		t.Fatalf("startDNSInterception(proxy): %v", err)
	}
	if !fake.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_DNSOR chain not created in proxy mode")
	}
	stop()
	cancel()
	if a.dnsMITM != nil {
		_ = a.dnsMITM.Close()
	}
	if fake.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_DNSOR chain not cleaned up on stop")
	}

	// 2. Auto mode + DisableRemap53=true forces proxy mode without PortRemap.
	cfg2 := cfg
	cfg2.DNSProxy.Mode = models.DNSModeAuto
	cfg2.DNSProxy.DisableRemap53 = true
	a.config.Store(&cfg2)
	ctx2, cancel2 := context.WithCancel(context.Background())
	stop2, err := a.startDNSInterception(ctx2, errChan, addrs)
	if err != nil {
		cancel2()
		t.Fatalf("startDNSInterception(auto+disableRemap53): %v", err)
	}
	if fake.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_DNSOR should not be created when DisableRemap53=true")
	}
	stop2()
	cancel2()
	if a.dnsMITM != nil {
		_ = a.dnsMITM.Close()
	}

	// 2b. Auto mode + ForceRemap53=true forces proxy mode and installs foreign redirect rules.
	cfgForce := cfg
	cfgForce.DNSProxy.Mode = models.DNSModeAuto
	cfgForce.DNSProxy.DisableRemap53 = false
	cfgForce.DNSProxy.ForceRemap53 = true
	cfgForce.DNSProxy.ForceRemap53Exclude = []string{"8.8.8.8", "1.1.1.0/24"}
	cfgForce.Link = []string{"br0"}
	if err := validateAppConfig(&cfgForce); err != nil {
		t.Fatalf("validateAppConfig(forceRemap53): %v", err)
	}
	a.config.Store(&cfgForce)
	ctxForce, cancelForce := context.WithCancel(context.Background())
	stopForce, err := a.startDNSInterception(ctxForce, errChan, addrs)
	if err != nil {
		cancelForce()
		t.Fatalf("startDNSInterception(auto+forceRemap53): %v", err)
	}
	if !fake.ChainExists("nat", "MT_DNSOR") {
		t.Error("MT_DNSOR not created when ForceRemap53=true")
	}
	if got := fake.GetRules("nat", "MT_DNSOR"); len(got) < 10 {
		t.Errorf("MT_DNSOR missing forceRemap53 rules: %v", got)
	}
	stopForce()
	cancelForce()
	if a.dnsMITM != nil {
		_ = a.dnsMITM.Close()
	}

	cfgBadExclude := cfgForce
	cfgBadExclude.DNSProxy.ForceRemap53Exclude = []string{"not-an-ip"}
	if err := validateAppConfig(&cfgBadExclude); err == nil {
		t.Error("validateAppConfig accepted invalid forceRemap53Exclude")
	}

	// When unprivileged, NFQUEUE open fails: Mode=nfqueue returns error, Mode=auto falls back to proxy.
	if os.Geteuid() != 0 {
		cfg3 := cfg
		cfg3.DNSProxy.Mode = models.DNSModeNFQueue
		a.config.Store(&cfg3)
		if _, err := a.startDNSInterception(context.Background(), errChan, addrs); err == nil {
			t.Error("Mode=nfqueue succeeded without privileges")
		}

		cfg4 := cfg
		cfg4.DNSProxy.Mode = models.DNSModeAuto
		cfg4.DNSProxy.DisableRemap53 = false
		a.config.Store(&cfg4)
		ctx4, cancel4 := context.WithCancel(context.Background())
		stop4, err := a.startDNSInterception(ctx4, errChan, addrs)
		if err != nil {
			cancel4()
			t.Fatalf("Mode=auto fallback failed: %v", err)
		}
		stop4()
		cancel4()
		if a.dnsMITM != nil {
			_ = a.dnsMITM.Close()
		}
	}
}

func TestStartFakeIPAndForceCommitAndInterfaceEvents(t *testing.T) {
	restoreDelay := iptables.SetCommitRetryDelay(0)
	t.Cleanup(restoreDelay)

	nfh, fake := newFakeHelper(t)
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.FakeIP.Enabled = false
	a := &App{nfHelper: nfh}
	a.config.Store(&cfg)

	// startFakeIP disabled -> no-op
	stop, err := a.startFakeIP(context.Background())
	if err != nil || a.fakeIP != nil {
		t.Fatalf("disabled startFakeIP = (%v, %v)", a.fakeIP, err)
	}
	stop()

	// startFakeIP invalid pool -> error
	cfg.DNSProxy.FakeIP.Enabled = true
	cfg.DNSProxy.FakeIP.Pool = []string{"not-a-cidr"}
	a.config.Store(&cfg)
	if _, err := a.startFakeIP(context.Background()); err == nil {
		t.Fatal("startFakeIP with bad pool succeeded")
	}

	// startFakeIP valid dual-stack pool on IPv4-only helper filters out IPv6 and creates FAKEIP chain.
	cfg.DNSProxy.FakeIP.Pool = []string{"198.19.0.0/16", "2001:2::/112"}
	a.config.Store(&cfg)
	ctx, cancel := context.WithCancel(context.Background())
	stop, err = a.startFakeIP(ctx)
	if err != nil || a.fakeIP == nil || !nfh.FakeIP {
		cancel()
		t.Fatalf("enabled startFakeIP = (%v, %v)", a.fakeIP, err)
	}
	if !fake.ChainExists("nat", "MT_FAKEIP") {
		t.Error("MT_FAKEIP chain not created")
	}
	cancel()
	stop()
	if fake.ChainExists("nat", "MT_FAKEIP") {
		t.Error("MT_FAKEIP chain not removed by stop")
	}

	// ForceCommitIPTables: nil helper -> nil; real fake helper -> commits and invokes requestRetry.
	if err := (&App{}).ForceCommitIPTables("", ""); err != nil {
		t.Fatalf("ForceCommitIPTables(nil) = %v", err)
	}
	var retried atomic.Int32
	trigger := func() { retried.Add(1) }
	a.requestRetry.Store(&trigger)
	if err := a.ForceCommitIPTables("", ""); err != nil || retried.Load() != 1 {
		t.Fatalf("ForceCommitIPTables = (%v, retried=%d)", err, retried.Load())
	}
	// Unregistered table ("raw") and disabled family ("ip6tables") skip Commit and retry.
	if err := a.ForceCommitIPTables("iptables", "raw"); err != nil || retried.Load() != 1 {
		t.Fatalf("ForceCommitIPTables(raw) = (%v, retried=%d), want skipped", err, retried.Load())
	}
	if err := a.ForceCommitIPTables("ip6tables", "nat"); err != nil || retried.Load() != 1 {
		t.Fatalf("ForceCommitIPTables(ip6tables) = (%v, retried=%d), want skipped", err, retried.Load())
	}
	// Registered table on enabled family commits and triggers retry.
	_ = nfh.IPTables4.SetChain("nat", "MT_TEST", [][]string{{"-j", "RETURN"}})
	if err := a.ForceCommitIPTables("iptables", "nat"); err != nil || retried.Load() != 2 {
		t.Fatalf("ForceCommitIPTables(nat) = (%v, retried=%d), want retried=2", err, retried.Load())
	}

	// applyInterfaceEvents & refreshLinks with enabled router
	router := nfh.Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	a.router = router
	events := newInterfaceEvents()
	events.putLink("wg0", netlink.LinkUpdate{Link: &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "wg0"}}})
	if hadAddrs := a.applyInterfaceEvents(events); hadAddrs {
		t.Error("applyInterfaceEvents without addrs returned true")
	}
	events.putAddr("wg0", netlink.AddrUpdate{LinkIndex: 1, NewAddr: true})
	if hadAddrs := a.applyInterfaceEvents(events); !hadAddrs {
		t.Error("applyInterfaceEvents with addrs returned false")
	}
	a.refreshLinks()
	_ = router.Disable()

	// Brief yield so startDNSListeners goroutines finish closing cleanly if any.
	time.Sleep(time.Millisecond)
}

type countingFakeExec struct {
	*iptables.FakeIPTables
	saves atomic.Int32
}

func (c *countingFakeExec) Save() ([]byte, error) {
	c.saves.Add(1)
	return c.FakeIPTables.Save()
}

func TestForceCommitIPTablesFiltering(t *testing.T) {
	restoreDelay := iptables.SetCommitRetryDelay(0)
	t.Cleanup(restoreDelay)

	exec4 := &countingFakeExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4)}
	exec6 := &countingFakeExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv6)}
	ipt4 := iptables.NewIPTables(exec4)
	ipt6 := iptables.NewIPTables(exec6)
	for _, ipt := range []*iptables.IPTables{ipt4, ipt6} {
		_ = ipt.RegisterChainPatch("filter", "FORWARD")
		_ = ipt.RegisterChainPatch("nat", "PREROUTING")
		_ = ipt.RegisterChainPatch("mangle", "PREROUTING")
	}

	a := &App{nfHelper: &netfilterTools.Helper{
		ChainPrefix: "MT_",
		IpsetPrefix: "mt_",
		IPTables4:   ipt4,
		IPTables6:   ipt6,
	}}
	cfg := constant.DefaultAppConfig
	a.config.Store(&cfg)

	var retried atomic.Int32
	trigger := func() { retried.Add(1) }
	a.requestRetry.Store(&trigger)

	// 1. ip6tables with dual-stack enabled commits only IPv6 and leaves IPv4 untouched.
	_ = ipt4.SetChain("nat", "MT_V4_ONLY", [][]string{{"-j", "RETURN"}})
	_ = ipt6.SetChain("nat", "MT_V6_ONLY", [][]string{{"-j", "RETURN"}})
	if err := a.ForceCommitIPTables("ip6tables", "nat"); err != nil {
		t.Fatalf("ForceCommitIPTables(ip6tables, nat) = %v", err)
	}
	if exec4.saves.Load() != 0 || exec4.ChainExists("nat", "MT_V4_ONLY") {
		t.Fatalf("IPv4 unexpectedly committed on ip6tables hook: saves=%d", exec4.saves.Load())
	}
	if exec6.saves.Load() != 1 || !exec6.ChainExists("nat", "MT_V6_ONLY") || retried.Load() != 1 {
		t.Fatalf("IPv6 not committed as expected: saves=%d retried=%d", exec6.saves.Load(), retried.Load())
	}

	// 2. Unknown nfType falls back to both families.
	if err := a.ForceCommitIPTables("unknown", "nat"); err != nil {
		t.Fatalf("ForceCommitIPTables(unknown, nat) = %v", err)
	}
	if exec4.saves.Load() != 1 || !exec4.ChainExists("nat", "MT_V4_ONLY") || exec6.saves.Load() != 2 || retried.Load() != 2 {
		t.Fatalf("unknown type fallback failed: v4=%d v6=%d retried=%d", exec4.saves.Load(), exec6.saves.Load(), retried.Load())
	}

	// 3. Keenetic raw_out: skipped until registered, then committed only on families that have it.
	if err := a.ForceCommitIPTables("iptables", "raw_out"); err != nil {
		t.Fatalf("ForceCommitIPTables(iptables, raw_out unregistered) = %v", err)
	}
	if exec4.saves.Load() != 1 || exec6.saves.Load() != 2 || retried.Load() != 2 {
		t.Fatalf("unregistered raw_out was not skipped: v4=%d v6=%d retried=%d", exec4.saves.Load(), exec6.saves.Load(), retried.Load())
	}
	_ = ipt4.SetChain("raw_out", "MT_EGRESS", [][]string{{"-j", "RETURN"}})
	if err := a.ForceCommitIPTables("ip6tables", "raw_out"); err != nil {
		t.Fatalf("ForceCommitIPTables(ip6tables, raw_out) = %v", err)
	}
	if exec4.saves.Load() != 1 || exec6.saves.Load() != 2 || retried.Load() != 2 {
		t.Fatalf("ip6tables raw_out should be skipped when only IPv4 has raw_out: v4=%d v6=%d retried=%d", exec4.saves.Load(), exec6.saves.Load(), retried.Load())
	}
	if err := a.ForceCommitIPTables("iptables", "raw_out"); err != nil {
		t.Fatalf("ForceCommitIPTables(iptables, raw_out) = %v", err)
	}
	if exec4.saves.Load() != 2 || !exec4.ChainExists("raw_out", "MT_EGRESS") || exec6.saves.Load() != 2 || retried.Load() != 3 {
		t.Fatalf("registered raw_out not committed on IPv4 only: v4=%d v6=%d retried=%d", exec4.saves.Load(), exec6.saves.Load(), retried.Load())
	}

	// 4. Sequence of events across different tables verifies exact Commit and retry counts.
	exec4.saves.Store(0)
	exec6.saves.Store(0)
	retried.Store(0)
	events := []struct {
		nfType, table          string
		wantV4, wantV6, wantRt int32
	}{
		{"iptables", "raw", 0, 0, 0},
		{"ip6tables", "raw", 0, 0, 0},
		{"iptables", "filter", 1, 0, 1},
		{"iptables", "nat", 2, 0, 2},
		{"iptables", "mangle", 3, 0, 3},
		{"ip6tables", "mangle", 3, 1, 4},
		{"", "raw_out", 4, 1, 5},
		{"", "", 5, 2, 6},
	}
	for _, ev := range events {
		if err := a.ForceCommitIPTables(ev.nfType, ev.table); err != nil {
			t.Fatalf("ForceCommitIPTables(%q, %q) = %v", ev.nfType, ev.table, err)
		}
		if exec4.saves.Load() != ev.wantV4 || exec6.saves.Load() != ev.wantV6 || retried.Load() != ev.wantRt {
			t.Fatalf("after (%q, %q): v4=%d v6=%d retried=%d, want (%d, %d, %d)",
				ev.nfType, ev.table, exec4.saves.Load(), exec6.saves.Load(), retried.Load(), ev.wantV4, ev.wantV6, ev.wantRt)
		}
	}
}
