//go:build testing

package magitrickle

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"magitrickle/app"
	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/routing"
	"magitrickle/updater"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/dnsNFQueue"
	"magitrickle/utils/fakeIP"
	"magitrickle/utils/intID"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/miekg/dns"
	"github.com/rs/zerolog"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

type stubQueueInterceptor struct {
	errCh  chan error
	closed atomic.Bool
}

func (s *stubQueueInterceptor) Err() <-chan error { return s.errCh }
func (s *stubQueueInterceptor) Close() error {
	s.closed.Store(true)
	return nil
}

type failingExec struct {
	*iptables.FakeIPTables
	fail       atomic.Bool
	failOnCall atomic.Int32
	calls      atomic.Int32
}

func (f *failingExec) Restore(data []byte) error {
	n := f.calls.Add(1)
	if f.fail.Load() || (f.failOnCall.Load() > 0 && n >= f.failOnCall.Load()) {
		return errors.New("iptables restore failed")
	}
	return f.FakeIPTables.Restore(data)
}

func newSwitchableHelper(t *testing.T) (*netfilterTools.Helper, *failingExec) {
	t.Helper()
	fe := &failingExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4)}
	ipt := iptables.NewIPTables(fe)
	return &netfilterTools.Helper{
		ChainPrefix: "MT_",
		IpsetPrefix: "mt_",
		IPTables4:   ipt,
	}, fe
}

func patchStartDeps(t *testing.T) (linkCh chan netlink.LinkUpdate, addrCh chan netlink.AddrUpdate, fe *failingExec) {
	t.Helper()
	origNF := newNetfilterHelper
	origLinkSub := subscribeLinkUpdatesFn
	origAddrSub := subscribeAddrUpdatesFn
	origHTTP := setupHTTPFn
	origUnix := setupUnixSocketFn
	origLinkAddrs := linkAddrsFn
	origCache := dnsCachePath
	origOpenQ := openDNSQueue
	origLinkByIdx := linkByIndex
	origDelay := iptables.SetCommitRetryDelay(0)

	t.Cleanup(func() {
		newNetfilterHelper = origNF
		subscribeLinkUpdatesFn = origLinkSub
		subscribeAddrUpdatesFn = origAddrSub
		setupHTTPFn = origHTTP
		setupUnixSocketFn = origUnix
		linkAddrsFn = origLinkAddrs
		dnsCachePath = origCache
		openDNSQueue = origOpenQ
		linkByIndex = origLinkByIdx
		origDelay()
	})

	linkCh = make(chan netlink.LinkUpdate, 4)
	addrCh = make(chan netlink.AddrUpdate, 4)
	nfh, fexec := newSwitchableHelper(t)
	fe = fexec

	newNetfilterHelper = func(string, string, bool, bool, uint32) (*netfilterTools.Helper, error) {
		return nfh, nil
	}
	subscribeLinkUpdatesFn = func() (chan netlink.LinkUpdate, chan struct{}, error) {
		return linkCh, make(chan struct{}), nil
	}
	subscribeAddrUpdatesFn = func() (chan netlink.AddrUpdate, chan struct{}, error) {
		return addrCh, make(chan struct{}), nil
	}
	setupHTTPFn = func(context.Context, app.Main, chan error) (*http.Server, error) {
		return &http.Server{}, nil
	}
	setupUnixSocketFn = func(context.Context, app.Main, chan error) (*http.Server, error) {
		return &http.Server{}, nil
	}
	linkAddrsFn = func([]string) ([]netlink.Addr, error) {
		return []netlink.Addr{{IPNet: &net.IPNet{IP: net.IPv4(192, 168, 1, 1), Mask: net.CIDRMask(24, 32)}}}, nil
	}
	dnsCachePath = filepath.Join(t.TempDir(), "dns-cache.gob")
	return linkCh, addrCh, fe
}

func newLoadedApp(t *testing.T) *App {
	t.Helper()
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.Mode = models.DNSModeProxy
	cfg.DNSProxy.Host = models.AppConfigDNSProxyServer{Address: "127.0.0.1", Port: 0}
	cfg.HTTPWeb.Enabled = false
	a := &App{updater: updater.New()}
	a.config.Store(&cfg)
	a.configLoaded.Store(true)
	return a
}

func TestStartFullLifecycleAndErrorPaths(t *testing.T) {
	t.Run("happy path with cached DNS, netlink events, and clean shutdown", func(t *testing.T) {
		linkCh, addrCh, _ := patchStartDeps(t)
		origDebounce := retryRoutingDebounce
		retryRoutingDebounce = 5 * time.Millisecond
		t.Cleanup(func() { retryRoutingDebounce = origDebounce })
		linkByIndex = func(int) (netlink.Link, error) {
			return &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 5, Name: "wg0", Flags: net.FlagUp}}, nil
		}

		// Pre-populate DNS cache file so LoadFile restores >0 records.
		rc := recordsCache.New()
		rc.AddAddress("cached.example", net.IPv4(1, 2, 3, 4).To4(), 300)
		if err := rc.SaveFile(dnsCachePath); err != nil {
			t.Fatal(err)
		}

		a := newLoadedApp(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- a.Start(ctx) }()

		// Wait until service enters steady state (requestRetry stored).
		deadline := time.Now().Add(3 * time.Second)
		for a.requestRetry.Load() == nil && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if a.requestRetry.Load() == nil {
			cancel()
			t.Fatal("Start did not reach steady state")
		}

		linkCh <- netlink.LinkUpdate{
			Header: unix.NlMsghdr{Type: unix.RTM_NEWLINK},
			Link:   &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Index: 5, Name: "wg0", Flags: net.FlagUp}},
		}
		addrCh <- netlink.AddrUpdate{
			LinkIndex:   5,
			NewAddr:     true,
			LinkAddress: net.IPNet{IP: net.IPv4(10, 0, 0, 2), Mask: net.CIDRMask(24, 32)},
		}
		time.Sleep(40 * time.Millisecond)

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Start returned error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Start did not shut down")
		}
		if _, err := os.Stat(dnsCachePath); err != nil {
			t.Errorf("DNS cache file not saved on shutdown: %v", err)
		}
	})

	t.Run("background error on errChan stops Start cleanly", func(t *testing.T) {
		patchStartDeps(t)
		q := &stubQueueInterceptor{errCh: make(chan error, 1)}
		openDNSQueue = func(uint16, int, dnsNFQueue.Hook) (dnsQueueInterceptor, error) {
			return q, nil
		}
		a := newLoadedApp(t)
		cfg := a.Config()
		cfg.DNSProxy.Mode = models.DNSModeNFQueue
		a.config.Store(&cfg)

		// Corrupt cache file triggers warn log but does not abort startup.
		_ = os.WriteFile(dnsCachePath, []byte("not-a-gob"), 0o600)

		done := make(chan error, 1)
		go func() { done <- a.Start(context.Background()) }()

		q.errCh <- errors.New("nfqueue read fatal")
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "nfqueue read fatal") {
				t.Fatalf("Start err = %v, want nfqueue read fatal", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Start did not exit after errChan error")
		}
		if !q.closed.Load() {
			t.Error("queue interceptor was not closed on shutdown")
		}
	})

	t.Run("startup failure rollback stages", func(t *testing.T) {
		// ErrConfigNotLoaded without configErr.
		if err := (&App{}).Start(context.Background()); !errors.Is(err, ErrConfigNotLoaded) {
			t.Fatalf("Start without config = %v", err)
		}

		cases := []struct {
			name    string
			setup   func(a *App, fe *failingExec)
			wantSub string
		}{
			{
				name: "netfilter helper error",
				setup: func(*App, *failingExec) {
					newNetfilterHelper = func(string, string, bool, bool, uint32) (*netfilterTools.Helper, error) {
						return nil, errors.New("nf init boom")
					}
				},
				wantSub: "netfilter helper init fail",
			},
			{
				name: "CleanIPTables error",
				setup: func(_ *App, fe *failingExec) {
					fe.SetInitialRules("filter", "MT_STALE", [][]string{{"-j", "RETURN"}})
					fe.fail.Store(true)
				},
				wantSub: "failed to clear iptables",
			},
			{
				name: "subscribeLinkUpdates error",
				setup: func(*App, *failingExec) {
					subscribeLinkUpdatesFn = func() (chan netlink.LinkUpdate, chan struct{}, error) {
						return nil, nil, errors.New("link sub fail")
					}
				},
				wantSub: "link sub fail",
			},
			{
				name: "subscribeAddrUpdates error",
				setup: func(*App, *failingExec) {
					subscribeAddrUpdatesFn = func() (chan netlink.AddrUpdate, chan struct{}, error) {
						return nil, nil, errors.New("addr sub fail")
					}
				},
				wantSub: "addr sub fail",
			},
			{
				name: "SetupHTTP error",
				setup: func(*App, *failingExec) {
					setupHTTPFn = func(context.Context, app.Main, chan error) (*http.Server, error) {
						return nil, errors.New("http bind fail")
					}
				},
				wantSub: "setup http fail",
			},
			{
				name: "SetupUnixSocket error closes httpServer",
				setup: func(*App, *failingExec) {
					setupUnixSocketFn = func(context.Context, app.Main, chan error) (*http.Server, error) {
						return nil, errors.New("unix bind fail")
					}
				},
				wantSub: "setup unix socket fail",
			},
			{
				name: "linkAddrs error",
				setup: func(*App, *failingExec) {
					linkAddrsFn = func([]string) ([]netlink.Addr, error) {
						return nil, errors.New("missing link")
					}
				},
				wantSub: "missing link",
			},
			{
				name: "startFakeIP error",
				setup: func(a *App, _ *failingExec) {
					cfg := a.Config()
					cfg.DNSProxy.FakeIP.Enabled = true
					cfg.DNSProxy.FakeIP.Pool = []string{"bad-cidr"}
					a.config.Store(&cfg)
				},
				wantSub: "fakeIP.pool",
			},
			{
				name: "startDNSInterception error",
				setup: func(a *App, _ *failingExec) {
					cfg := a.Config()
					cfg.DNSProxy.Mode = models.DNSModeNFQueue
					a.config.Store(&cfg)
					openDNSQueue = func(uint16, int, dnsNFQueue.Hook) (dnsQueueInterceptor, error) {
						return nil, errors.New("no nfqueue")
					}
				},
				wantSub: "failed to start NFQUEUE",
			},
			{
				name: "router.Enable error",
				setup: func(a *App, fe *failingExec) {
					cfg := a.Config()
					cfg.DNSProxy.Mode = models.DNSModeNFQueue
					a.config.Store(&cfg)
					openDNSQueue = func(uint16, int, dnsNFQueue.Hook) (dnsQueueInterceptor, error) {
						return &stubQueueInterceptor{errCh: make(chan error, 1)}, nil
					}
					// Call 1 is DNSQueue.Enable; call 2 is router.Enable.
					fe.failOnCall.Store(2)
				},
				wantSub: "failed to enable router",
			},
			{
				name: "panic recovery inside Start",
				setup: func(*App, *failingExec) {
					setupHTTPFn = func(context.Context, app.Main, chan error) (*http.Server, error) {
						panic("synthetic startup panic")
					}
				},
				wantSub: "panic: synthetic startup panic",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, _, fe := patchStartDeps(t)
				a := newLoadedApp(t)
				tc.setup(a, fe)
				err := a.Start(context.Background())
				if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("Start err = %v, want substring %q", err, tc.wantSub)
				}
				if a.enabled.Load() {
					t.Error("enabled flag still true after failed Start")
				}
			})
		}

		// SaveFile warn path on shutdown (dnsCachePath is an existing directory) + non-fatal ApplyError on startup.
		t.Run("cache save warn and non-fatal startup route error", func(t *testing.T) {
			patchStartDeps(t)
			if err := os.MkdirAll(dnsCachePath, 0o700); err != nil {
				t.Fatal(err)
			}
			a := newLoadedApp(t)
			a.groups = []*models.Group{{
				ID: intID.ID{1, 2, 3, 4}, Name: "g", Color: "#ffffff", Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority,
			}}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- a.Start(ctx) }()
			time.Sleep(40 * time.Millisecond)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Start returned error: %v", err)
			}
		})
	})
}

func TestStartDNSQueueAndProxyErrorPaths(t *testing.T) {
	restoreDelay := iptables.SetCommitRetryDelay(0)
	t.Cleanup(restoreDelay)
	origOpenQ := openDNSQueue
	t.Cleanup(func() { openDNSQueue = origOpenQ })

	nfh, fe := newSwitchableHelper(t)
	_ = nfh.IPTables4.RegisterChainPatch("mangle", "POSTROUTING")
	_ = nfh.IPTables4.RegisterChainPatch("nat", "PREROUTING")

	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.Host = models.AppConfigDNSProxyServer{Address: "127.0.0.1", Port: 0}
	a := &App{nfHelper: nfh}
	a.config.Store(&cfg)

	// startDNSQueue closes interceptor when queue.Enable() fails.
	q := &stubQueueInterceptor{errCh: make(chan error, 1)}
	openDNSQueue = func(uint16, int, dnsNFQueue.Hook) (dnsQueueInterceptor, error) { return q, nil }
	fe.fail.Store(true)
	if _, err := a.startDNSQueue(context.Background(), make(chan error, 1)); err == nil {
		t.Fatal("expected startDNSQueue error when iptables fails")
	}
	if !q.closed.Load() {
		t.Error("interceptor not closed when queue.Enable failed")
	}

	// startDNSProxy fails when overrider.Enable() fails.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs := []netlink.Addr{{IPNet: &net.IPNet{IP: net.IPv4(192, 168, 1, 1), Mask: net.CIDRMask(24, 32)}}}
	if _, err := a.startDNSProxy(ctx, make(chan error, 4), addrs); err == nil {
		t.Fatal("expected startDNSProxy error when PortRemap fails")
	}
	if a.dnsMITM != nil {
		_ = a.dnsMITM.Close()
	}

	// ForceCommitIPTables error path (with a staged change so Commit invokes Restore).
	_ = nfh.IPTables4.SetChain("nat", "MT_X", [][]string{{"-j", "RETURN"}})
	if err := a.ForceCommitIPTables("", ""); err == nil {
		t.Fatal("expected ForceCommitIPTables error")
	}
}

func TestLinkAddrsAndListInterfaces(t *testing.T) {
	if _, err := linkAddrs([]string{"definitely-nonexistent-iface-xyz"}); err == nil {
		t.Fatal("linkAddrs accepted nonexistent interface")
	}
	addrs, err := linkAddrs([]string{"lo"})
	if err != nil || len(addrs) == 0 {
		t.Fatalf("linkAddrs([lo]) = (%v, %v)", addrs, err)
	}

	a := newLoadedApp(t)
	cfg := a.Config()
	cfg.ShowAllInterfaces = true
	a.config.Store(&cfg)
	ifaces, err := a.ListInterfaces()
	if err != nil || len(ifaces) == 0 {
		t.Fatalf("ListInterfaces = (%v, %v)", ifaces, err)
	}
}

func TestSaveAndLoadConfigPathsAndYAMLWriterErrors(t *testing.T) {
	origDir := defaultStateDir
	origVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() {
		defaultStateDir = origDir
		constant.Version = origVer
	})

	dir := t.TempDir()
	defaultStateDir = filepath.Join(dir, "state")

	a := &App{}
	// SaveConfig refused before LoadConfig.
	if err := a.SaveConfig(); !errors.Is(err, ErrConfigNotLoaded) {
		t.Fatalf("SaveConfig before LoadConfig = %v", err)
	}
	// LoadConfig on nonexistent file marks configLoaded=true.
	if err := a.LoadConfig(); err != nil {
		t.Fatalf("LoadConfig missing file: %v", err)
	}
	if err := a.AddGroup(&models.Group{
		ID:        intID.ID{1, 2, 3, 4},
		Name:      "saved",
		Color:     "#112233",
		Interface: "wg0",
		Enable:    true,
		Priority:  models.DefaultGroupPriority,
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveConfig(); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	b := &App{}
	if err := b.LoadConfig(); err != nil || len(b.Groups()) != 1 {
		t.Fatalf("reload saved config: err=%v groups=%d", err, len(b.Groups()))
	}

	// LoadConfig error stores configErr when never loaded.
	_ = os.WriteFile(filepath.Join(defaultStateDir, appConfigFileName), []byte("configVersion: \"9.9\"\n"), 0o600)
	c := &App{}
	if err := c.LoadConfig(); !errors.Is(err, ErrConfigUnsupportedVersion) {
		t.Fatalf("bad version LoadConfig = %v", err)
	}
	if c.configErr.Load() == nil {
		t.Error("configErr not stored")
	}

	// SaveConfig fails when defaultStateDir is a file (MkdirAll error).
	blockingFile := filepath.Join(dir, "blocker")
	_ = os.WriteFile(blockingFile, []byte("x"), 0o600)
	defaultStateDir = blockingFile
	if err := a.SaveConfig(); err == nil {
		t.Fatal("SaveConfig succeeded with file as folder")
	}

	// SaveConfig fails when config.yaml is a directory (rename error).
	defaultStateDir = filepath.Join(dir, "state2")
	_ = os.MkdirAll(filepath.Join(defaultStateDir, appConfigFileName), 0o700)
	if err := a.SaveConfig(); err == nil {
		t.Fatal("SaveConfig succeeded over directory")
	}

	// loadConfigDir rejects duplicate group IDs and duplicate subscription IDs.
	dupSubDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dupSubDir, rulesFileName), []byte(`configVersion: "0.1"
subscriptions:
  - id: "11223344"
    name: "a"
    url: "http://example.test/a"
  - id: "11223344"
    name: "b"
    url: "http://example.test/b"
`), 0o600)
	if err := (&App{stateDir: dupSubDir}).LoadConfig(); err == nil {
		t.Fatal("duplicate subscription IDs accepted")
	}

	dupGrpDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dupGrpDir, rulesFileName), []byte(`configVersion: "0.1"
groups:
  - id: "11223344"
    name: "a"
  - id: "11223344"
    name: "b"
`), 0o600)
	if err := (&App{stateDir: dupGrpDir}).LoadConfig(); err == nil {
		t.Fatal("duplicate group IDs accepted")
	}

	// writeAppConfigYAML & writeRulesYAML return write error from failing io.Writer at every write step,
	// and handle special escapes (\a, \b, \v, \f) and nil elements in groups/rules/subscriptions.
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.FakeIP.Enabled = true
	cfg.KeeneticPolicy = models.AppConfigKeeneticPolicy{Enabled: true, PolicyID: "Policy0", Mode: models.KeeneticPolicyModeInclude}
	groups := []*models.Group{
		nil,
		{
			ID: intID.ID{1}, Name: "g\a\b\v\f", Color: "#ffffff", Interface: "wg0", Enable: true, Priority: 300,
			Rules: []*models.Rule{nil, {ID: intID.ID{2}, Type: "domain", Rule: "a.test", Enable: true}},
		},
	}
	disabled := false
	subs := []*models.Subscription{
		nil,
		{
			ID: intID.ID{3}, Name: "s", Interface: "wg0", FetchInterface: "eth0", Enable: true, Priority: 100,
			URL: "http://a.test", Interval: 60, LastUpdate: 100,
			Overrides: []models.SubscriptionOverride{{Rule: "b.test", Type: "domain", Enable: &disabled}},
			Rules:     []*models.SubscriptionRule{nil, {ID: intID.ID{4}, Type: "namespace", Rule: "b.test", Enable: true}},
		},
	}
	var appBuf bytes.Buffer
	if err := writeAppConfigYAML(&appBuf, "0.9.0", &cfg); err != nil {
		t.Fatalf("writeAppConfigYAML full: %v", err)
	}
	for limit := 0; limit < appBuf.Len(); limit += 19 {
		fw := &limitWriter{max: limit}
		if err := writeAppConfigYAML(fw, "0.9.0", &cfg); err == nil {
			t.Fatalf("writeAppConfigYAML succeeded with writer limit %d", limit)
		}
	}
	var rulesBuf bytes.Buffer
	if err := writeRulesYAML(&rulesBuf, "0.9.0", groups, subs); err != nil {
		t.Fatalf("writeRulesYAML full: %v", err)
	}
	if !strings.Contains(rulesBuf.String(), `\a\b\v\f`) || !strings.Contains(rulesBuf.String(), "- null\n") {
		t.Fatalf("writeRulesYAML missing escapes or nulls:\n%s", rulesBuf.String())
	}
	for limit := 0; limit < rulesBuf.Len(); limit += 19 {
		fw := &limitWriter{max: limit}
		if err := writeRulesYAML(fw, "0.9.0", groups, subs); err == nil {
			t.Fatalf("writeRulesYAML succeeded with writer limit %d", limit)
		}
	}
	// Direct yamlWriter short-circuit guards when w.err != nil.
	yw := yamlWriter{bw: bufio.NewWriter(&bytes.Buffer{}), err: errors.New("sticky")}
	yw.writeBytes([]byte("x"))
	yw.writeUint32(42)
	yw.writeInt(7)

	// New() returns error when config file has unsupported version.
	badVerDir := t.TempDir()
	defaultStateDir = badVerDir
	_ = os.WriteFile(filepath.Join(badVerDir, appConfigFileName), []byte("configVersion: \"9.9\"\n"), 0o600)
	if _, err := New(); err == nil {
		t.Fatal("New() succeeded on unsupported config version")
	}

	// LoadConfig: non-ENOENT open error, invalid AppConfig, invalid KeeneticPolicy, and commitLocked rollback.
	if err := (&App{stateDir: "bad\x00path"}).LoadConfig(); err == nil {
		t.Fatal("LoadConfig accepted invalid path")
	}
	badAppDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(badAppDir, appConfigFileName), []byte("configVersion: \"0.1\"\napp:\n  netfilter:\n    iptables:\n      chainPrefix: \"\"\n"), 0o600)
	if err := (&App{stateDir: badAppDir}).LoadConfig(); err == nil {
		t.Fatal("LoadConfig accepted empty chainPrefix")
	}
	badPolicyDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(badPolicyDir, appConfigFileName), []byte("configVersion: \"0.1\"\napp:\n  keeneticPolicy:\n    enabled: true\n    mode: invalid\n"), 0o600)
	if err := (&App{stateDir: badPolicyDir}).LoadConfig(); err == nil {
		t.Fatal("LoadConfig accepted invalid keeneticPolicy")
	}
	validGrpDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(validGrpDir, rulesFileName), []byte("configVersion: \"0.1\"\ngroups:\n  - id: \"11223344\"\n    name: g\n    interface: wg0\n    enable: true\n"), 0o600)
	rbApp := newLoadedApp(t)
	rbApp.stateDir = validGrpDir
	rbApp.routing.Store(routing.New(&failCommitRouter{failOnCommit: true}, recordsCache.New()))
	if err := rbApp.LoadConfig(); err == nil {
		t.Fatal("LoadConfig succeeded despite failing routing commit")
	}
	if len(rbApp.Groups()) != 0 {
		t.Fatalf("groups not rolled back after failed commit: %v", rbApp.Groups())
	}

	// RemoveSubscriptionByID error propagation when routing commit fails.
	subID := intID.ID{9, 9, 9, 9}
	rbApp.stateMu.Lock()
	rbApp.subscriptions = []*models.Subscription{{ID: subID, Name: "s", Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority}}
	rbApp.stateMu.Unlock()
	if removed, err := rbApp.RemoveSubscriptionByID(subID); !removed || err == nil {
		t.Fatalf("RemoveSubscriptionByID fail = (%v, %v)", removed, err)
	}
}

type limitWriter struct {
	written int
	max     int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.written+len(p) > w.max {
		return 0, errors.New("short write")
	}
	w.written += len(p)
	return len(p), nil
}

func TestDNSListenersErrorAndMultiDomainBatch(t *testing.T) {
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.Host = models.AppConfigDNSProxyServer{Address: "invalid host name ::::", Port: 53}
	a := &App{recordsCache: recordsCache.New()}
	a.config.Store(&cfg)
	a.dnsMITM = a.newDNSProxy()
	defer a.dnsMITM.Close()

	errCh := make(chan error, 4)
	a.startDNSListeners(context.Background(), errCh)
	for range 2 {
		select {
		case err := <-errCh:
			if err == nil {
				t.Fatal("expected resolve error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for DNS listener resolve errors")
		}
	}

	// handleMessage with multiple owner domains in one answer exercises appendDomainAddress merge + split.
	router := &setRouter{routes: make(map[string]*setRoute)}
	a.routing.Store(routing.New(router, a.recordsCache))
	if err := a.AddGroup(&models.Group{
		ID: intID.ID{0, 0, 0, 1}, Name: "g", Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{
			{ID: intID.ID{0, 0, 0, 2}, Type: models.RuleTypeDomain, Rule: "one.test", Enable: true},
			{ID: intID.ID{0, 0, 0, 3}, Type: models.RuleTypeDomain, Rule: "two.test", Enable: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	msg := dns.Msg{
		MsgHdr: dns.MsgHdr{Response: true, Rcode: dns.RcodeSuccess},
		Answer: []dns.RR{
			&dns.A{Hdr: dns.RR_Header{Name: "one.test.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(203, 0, 113, 1).To4()},
			&dns.A{Hdr: dns.RR_Header{Name: "one.test.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(203, 0, 113, 2).To4()},
			&dns.A{Hdr: dns.RR_Header{Name: "two.test.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(203, 0, 113, 3).To4()},
		},
	}
	a.handleMessage(msg, nil, "udp")
	for _, ip := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"} {
		if !router.has(1, ip) {
			t.Errorf("multi-domain answer IP %s not routed", ip)
		}
	}

	// ListenUDP & ListenTCP bind errors via unassignable RFC 5737 address.
	cfgBind := a.Config()
	cfgBind.DNSProxy.Host = models.AppConfigDNSProxyServer{Address: "192.0.2.254", Port: 1}
	a.config.Store(&cfgBind)
	errCh2 := make(chan error, 4)
	a.startDNSListeners(context.Background(), errCh2)
	for range 2 {
		select {
		case err := <-errCh2:
			if err == nil {
				t.Fatal("expected bind error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for DNS listener bind errors")
		}
	}

	// logQuestions returns early when debug level is disabled.
	prevLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	logQuestions(msg, nil, "udp")
	zerolog.SetGlobalLevel(prevLevel)

	// handleMessage CNAME with table == nil, MatchDNS with table == nil, journalMatches(nil),
	// fillJournalAnswer with nil RR and reusable cached matches.
	aNoTbl := &App{recordsCache: recordsCache.New(), dnsJournal: dnsJournal.New(2)}
	aNoTbl.config.Store(&cfg)
	aNoTbl.handleMessage(dns.Msg{
		MsgHdr: dns.MsgHdr{Response: true, Rcode: dns.RcodeSuccess},
		Answer: []dns.RR{&dns.CNAME{Hdr: dns.RR_Header{Name: "a.test.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60}, Target: "b.test."}},
	}, nil, "udp")
	if got := aNoTbl.MatchDNS([]string{"a.test"}, nil); got != nil {
		t.Fatalf("MatchDNS(nil table) = %v, want nil", got)
	}
	if got := journalMatches(nil); got != nil {
		t.Fatalf("journalMatches(nil) = %v, want nil", got)
	}
	entry := dnsJournal.Entry{Name: "a.test"}
	aNoTbl.fillJournalAnswer(&entry, &dns.Msg{Answer: []dns.RR{nil}}, dnsMatchCache{
		valid: true,
		names: []string{"a.test"},
		matches: []routing.Match{{RuleSetName: "g"}},
	})
	if len(entry.Matches) != 1 {
		t.Fatalf("reused cached matches = %+v, want 1", entry.Matches)
	}

	// fake_ip.go edge cases: warnFakeIPOverlap against loopback, nat.Enable() failure, nil RR in handleFakeIP.
	warnFakeIPOverlap([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	nfhFail, feFail := newSwitchableHelper(t)
	_ = nfhFail.IPTables4.RegisterChainPatch("nat", "PREROUTING")
	feFail.fail.Store(true)
	aFake := newLoadedApp(t)
	aFake.nfHelper = nfhFail
	fcfg := aFake.Config()
	fcfg.DNSProxy.FakeIP.Enabled = true
	fcfg.DNSProxy.FakeIP.Pool = []string{"198.18.0.0/24"}
	aFake.config.Store(&fcfg)
	if _, err := aFake.startFakeIP(context.Background()); err == nil {
		t.Fatal("expected startFakeIP nat.Enable() failure")
	}
	aFake.recordsCache = recordsCache.New()
	aFake.fakeIP = fakeIP.New([]netip.Prefix{netip.MustParsePrefix("198.18.0.0/24")}, nil)
	aFake.handleFakeIP(dns.Msg{
		Question: []dns.Question{{Name: "nilrr.test.", Qtype: dns.TypeA}},
		Answer:   []dns.RR{nil},
	}, nil, "udp", true)
}

func TestSubscriptionAutoUpdateTickerAndRetrySchedule(t *testing.T) {
	origTick := subscriptionAutoUpdateTick
	subscriptionAutoUpdateTick = 5 * time.Millisecond
	t.Cleanup(func() { subscriptionAutoUpdateTick = origTick })

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("sub.example.test\n"))
	}))
	defer srv.Close()

	sid := intID.ID{0xaa, 0xbb, 0xcc, 0xdd}
	fcr := &failCommitRouter{failOnCommit: true}
	a := newLoadedApp(t)
	a.routing.Store(routing.New(fcr, recordsCache.New()))
	// Add disabled first so routing doesn't fail on AddSubscription, then replace with failing commit.
	a.stateMu.Lock()
	a.subscriptions = []*models.Subscription{{
		ID: sid, Name: "s", Interface: "wg0", Enable: true, URL: srv.URL, Interval: 60, Priority: models.DefaultSubscriptionPriority,
	}}
	a.stateMu.Unlock()

	// Ticker runs syncDueSubscriptions: fails to commit -> schedules retry -> next tick skips while before retryAt.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.StartSubscriptionAutoUpdate(ctx)
	}()
	time.Sleep(25 * time.Millisecond)
	cancel()
	<-done
	if hits.Load() != 1 {
		t.Fatalf("expected 1 fetch before retryAt backoff, got %d", hits.Load())
	}

	// SyncSubscriptionByID returns context error when sync lock is held.
	unlock, err := a.lockSubscriptionSync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, _, err := a.SyncSubscriptionByID(cctx, sid, time.Now(), "", nil); !errors.Is(err, app.ErrSubscriptionFetch) {
		t.Fatalf("locked SyncSubscriptionByID = %v", err)
	}
	if _, err := a.syncDueSubscriptions(cctx, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("locked syncDueSubscriptions = %v", err)
	}
	unlock()

	// Subscription deleted/changed mid-fetch in syncDueSubscriptions is skipped gracefully.
	fcr.failOnCommit = false
	a.stateMu.Lock()
	a.subscriptionRetryAt = nil
	a.stateMu.Unlock()
	started := make(chan struct{})
	cont := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-cont
		_, _ = w.Write([]byte("changed.example.test\n"))
	}))
	defer slowSrv.Close()

	a.stateMu.Lock()
	a.subscriptions = []*models.Subscription{{
		ID: sid, Name: "s", Interface: "wg0", Enable: true, URL: slowSrv.URL, Interval: 60, Priority: models.DefaultSubscriptionPriority,
	}}
	a.stateMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		_, err := a.syncDueSubscriptions(context.Background(), time.Now())
		errCh <- err
	}()
	<-started
	// Mutate URL mid-fetch -> sameFetchInput returns false -> skipped.
	a.stateMu.Lock()
	a.subscriptions[0] = a.subscriptions[0].Clone()
	a.subscriptions[0].URL = "http://other.invalid"
	a.stateMu.Unlock()
	close(cont)
	if err := <-errCh; err != nil {
		t.Fatalf("syncDueSubscriptions after mid-fetch change = %v", err)
	}

	// SyncSubscriptionByID publishSubscriptionsLocked error.
	fcr.failOnCommit = true
	a.stateMu.Lock()
	a.subscriptions = []*models.Subscription{{
		ID: sid, Name: "s", Interface: "wg0", Enable: true, URL: srv.URL, Interval: 60, Priority: models.DefaultSubscriptionPriority,
	}}
	a.stateMu.Unlock()
	if _, _, err := a.SyncSubscriptionByID(context.Background(), sid, time.Now(), "", nil); err == nil {
		t.Fatal("expected SyncSubscriptionByID commit error")
	}

	// syncDueSubscriptions: skip non-due sub, delete sub mid-fetch (idx < 0), and ctx cancel between two due subs.
	fcr.failOnCommit = false
	sid2 := intID.ID{0x11, 0x22, 0x33, 0x44}
	sid3 := intID.ID{0x55, 0x66, 0x77, 0x88}
	delStarted := make(chan struct{})
	delCont := make(chan struct{})
	delSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/del" {
			close(delStarted)
			<-delCont
		}
		_, _ = w.Write([]byte("ok.example.test\n"))
	}))
	defer delSrv.Close()

	a.stateMu.Lock()
	a.subscriptionRetryAt = map[intID.ID]time.Time{}
	a.subscriptions = []*models.Subscription{
		{ID: sid3, Name: "notdue", Interface: "wg0", Enable: false, URL: delSrv.URL, Interval: 60, Priority: models.DefaultSubscriptionPriority},
		{ID: sid, Name: "deleted", Interface: "wg0", Enable: true, URL: delSrv.URL + "/del", Interval: 60, Priority: models.DefaultSubscriptionPriority},
		{ID: sid2, Name: "second", Interface: "wg0", Enable: true, URL: delSrv.URL + "/second", Interval: 60, Priority: models.DefaultSubscriptionPriority},
	}
	a.stateMu.Unlock()

	c2, cancel2 := context.WithCancel(context.Background())
	errCh2 := make(chan error, 1)
	go func() {
		_, err := a.syncDueSubscriptions(c2, time.Now())
		errCh2 <- err
	}()
	<-delStarted
	a.stateMu.Lock()
	a.subscriptions = a.subscriptions[2:] // delete sid mid-fetch
	a.stateMu.Unlock()
	cancel2() // cancel before second due sub starts
	close(delCont)
	if err := <-errCh2; err != nil {
		t.Fatalf("syncDueSubscriptions delete+cancel = %v", err)
	}

	// StartSubscriptionAutoUpdate ticker error path (first sync finds no due sub because retryAt is future;
	// after retryAt passes, ticker triggers syncDueSubscriptions which returns commit error).
	fcr.failOnCommit = true
	a.stateMu.Lock()
	a.subscriptions = []*models.Subscription{{
		ID: sid, Name: "tickererr", Interface: "wg0", Enable: true, URL: srv.URL, Interval: 60, Priority: models.DefaultSubscriptionPriority,
	}}
	a.subscriptionRetryAt = map[intID.ID]time.Time{sid: time.Now().Add(8 * time.Millisecond)}
	a.stateMu.Unlock()
	tCtx, tCancel := context.WithCancel(context.Background())
	tDone := make(chan struct{})
	go func() {
		defer close(tDone)
		a.StartSubscriptionAutoUpdate(tCtx)
	}()
	time.Sleep(35 * time.Millisecond)
	tCancel()
	<-tDone
}
