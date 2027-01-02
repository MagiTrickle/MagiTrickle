package magitrickle

import (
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
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/fakeIP"
	"magitrickle/utils/intID"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/miekg/dns"
	"github.com/rs/zerolog"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

type failingNAT struct{}

func (failingNAT) Add([]netfilterTools.NATMapping) error { return errors.New("nat add failed") }
func (failingNAT) Set([]netfilterTools.NATMapping) error { return errors.New("nat set failed") }

type failCommitRouter struct {
	failOnCommit bool
}

func (r *failCommitRouter) Prepare(specs []netfilterTools.RouteSpec, _ map[string]bool) ([]routing.Route, error) {
	out := make([]routing.Route, len(specs))
	for i, s := range specs {
		out[i] = &fakeRoute{s}
	}
	return out, nil
}

func (r *failCommitRouter) Commit([]routing.Route) error {
	if r.failOnCommit {
		return errors.New("commit failed")
	}
	return nil
}

func TestAppMethodsAndErrorPaths(t *testing.T) {
	a := &App{dnsJournal: dnsJournal.New(2)}
	if a.DNSJournal() == nil {
		t.Fatal("DNSJournal() = nil")
	}
	if a.Updater() != nil {
		t.Fatal("zero App Updater() != nil")
	}
	if a.Config().Netfilter.IPTables.ChainPrefix == "" {
		t.Fatal("Config() fallback did not return defaults")
	}
	if a.Group(intID.ID{1}) != nil {
		t.Fatal("Group(missing) != nil")
	}
	if removed, err := a.RemoveGroup(intID.ID{1}); removed || err != nil {
		t.Fatalf("RemoveGroup(missing) = (%v, %v)", removed, err)
	}
	if removed, err := a.RemoveSubscriptionByID(intID.ID{1}); removed || err != nil {
		t.Fatalf("RemoveSubscriptionByID(missing) = (%v, %v)", removed, err)
	}

	gid := intID.ID{1, 2, 3, 4}
	if err := a.AddGroup(&models.Group{ID: gid, Name: "g1", Priority: models.DefaultGroupPriority}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UpdateGroup(intID.ID{9}, func(g *models.Group) (*models.Group, error) { return g, nil }); !errors.Is(err, app.ErrGroupNotFound) {
		t.Fatalf("UpdateGroup missing = %v", err)
	}
	if _, err := a.UpdateGroup(gid, func(*models.Group) (*models.Group, error) { return nil, errors.New("cb fail") }); err == nil {
		t.Fatal("UpdateGroup callback error ignored")
	}
	if _, err := a.UpdateGroup(gid, func(g *models.Group) (*models.Group, error) {
		c := g.Clone()
		c.ID = intID.ID{9, 9, 9, 9}
		return c, nil
	}); err == nil {
		t.Fatal("UpdateGroup allowed ID change")
	}
	if removed, err := a.RemoveGroup(gid); !removed || err != nil || len(a.Groups()) != 0 {
		t.Fatalf("RemoveGroup = (%v, %v)", removed, err)
	}

	sid := intID.ID{5, 6, 7, 8}
	if err := a.AddSubscription(&models.Subscription{ID: sid, Priority: models.DefaultSubscriptionPriority}); err != nil {
		t.Fatal(err)
	}
	if removed, err := a.RemoveSubscriptionByID(sid); !removed || err != nil || len(a.Subscriptions()) != 0 {
		t.Fatalf("RemoveSubscriptionByID = (%v, %v)", removed, err)
	}

	// Duplicate group/sub IDs & duplicate rule IDs
	if err := a.ReplaceGroups([]*models.Group{
		{ID: gid, Priority: models.DefaultGroupPriority},
		{ID: gid, Priority: models.DefaultGroupPriority},
	}); !errors.Is(err, app.ErrGroupIDConflict) {
		t.Fatalf("duplicate group = %v", err)
	}
	if err := a.AddGroup(&models.Group{
		ID:       gid,
		Priority: models.DefaultGroupPriority,
		Rules:    []*models.Rule{{ID: intID.ID{1}}, {ID: intID.ID{1}}},
	}); !errors.Is(err, app.ErrRuleIDConflict) {
		t.Fatalf("duplicate group rule = %v", err)
	}
	if err := a.ReplaceSubscriptions([]*models.Subscription{
		{ID: sid, Priority: models.DefaultSubscriptionPriority},
		{ID: sid, Priority: models.DefaultSubscriptionPriority},
	}); !errors.Is(err, app.ErrSubscriptionConflict) {
		t.Fatalf("duplicate sub = %v", err)
	}

	// commitLocked double failure (apply fails AND restore fails)
	fcr := &failCommitRouter{failOnCommit: true}
	a.routing.Store(routing.New(fcr, recordsCache.New()))
	err := a.AddGroup(&models.Group{ID: gid, Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority})
	if err == nil || !strings.Contains(err.Error(), "failed to restore previous state") {
		t.Fatalf("double commit fail = %v", err)
	}

	// retryRouting with nil table / pending failure
	a.retryRouting() // pending == true and still failing -> logs warn cleanly
	a.routing.Store(nil)
	a.retryRouting() // nil table no-op
}

func TestConfigLoadEdgeCases(t *testing.T) {
	a := &App{}
	dir := t.TempDir()

	// Missing file returns nil (uses defaults).
	if err := a.loadConfigFile(filepath.Join(dir, "nonexistent.yaml")); err != nil {
		t.Fatalf("missing config = %v", err)
	}

	// Directory at config path -> open/read error or decode error.
	if err := a.loadConfigFile(dir); err == nil {
		t.Fatal("directory config succeeded")
	}

	// Malformed YAML
	badYAML := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(badYAML, []byte(":\t:\n\t[invalid"), 0o600)
	if err := a.loadConfigFile(badYAML); err == nil {
		t.Fatal("malformed YAML succeeded")
	}

	// Unsupported version
	badVer := filepath.Join(dir, "ver.yaml")
	_ = os.WriteFile(badVer, []byte("configVersion: \"2.0\"\n"), 0o600)
	if err := a.loadConfigFile(badVer); !errors.Is(err, ErrConfigUnsupportedVersion) {
		t.Fatalf("unsupported version = %v", err)
	}

	// Legacy millisecond/second alignment + color normalization (bad -> #ffffff, uppercase -> lower)
	legacyPath := filepath.Join(dir, "legacy.yaml")
	legacyYAML := `configVersion: "0.1"
app:
  dnsProxy:
    timeout: 500
  netfilter:
    ipset:
      additionalTTL: 300
groups:
  - id: "01020304"
    name: "BadColor"
    color: "not-a-color"
    interface: "wg0"
    enable: true
  - id: "05060708"
    name: "UpperColor"
    color: "#AABBCC"
    interface: "wg0"
    enable: true
`
	_ = os.WriteFile(legacyPath, []byte(legacyYAML), 0o600)
	if err := a.loadConfigFile(legacyPath); err != nil {
		t.Fatalf("legacy config = %v", err)
	}
	if got := a.Config().DNSProxy.Timeout; got != 500*time.Millisecond {
		t.Errorf("Timeout = %v, want 500ms", got)
	}
	if got := a.Config().Netfilter.IPSet.AdditionalTTL; got != 300*time.Second {
		t.Errorf("AdditionalTTL = %v, want 300s", got)
	}
	if got := a.Group(intID.ID{1, 2, 3, 4}).Color; got != "#ffffff" {
		t.Errorf("bad color = %q, want #ffffff", got)
	}
	if got := a.Group(intID.ID{5, 6, 7, 8}).Color; got != "#aabbcc" {
		t.Errorf("upper color = %q, want #aabbcc", got)
	}

	// Save round-trip via saveConfigFileLocked
	oldVer := constant.Version
	constant.Version = "0.9.0"
	t.Cleanup(func() { constant.Version = oldVer })
	outPath := filepath.Join(dir, "saved.yaml")
	a.stateMu.RLock()
	err := a.saveConfigFileLocked(outPath)
	a.stateMu.RUnlock()
	if err != nil {
		t.Fatalf("saveConfigFileLocked: %v", err)
	}
	b := &App{}
	if err := b.loadConfigFile(outPath); err != nil || len(b.Groups()) != 2 {
		t.Fatalf("reload saved config: err=%v groups=%d", err, len(b.Groups()))
	}

	// Start error paths: ErrAlreadyRunning & ErrConfigNotLoaded with configErr.
	loadErr := errors.New("broken yaml")
	c := &App{}
	c.configErr.Store(&loadErr)
	if err := c.Start(context.Background()); !errors.Is(err, ErrConfigNotLoaded) || !errors.Is(err, loadErr) {
		t.Fatalf("Start with configErr = %v", err)
	}
	c.enabled.Store(true)
	if err := c.Start(context.Background()); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Start while running = %v", err)
	}
}

func TestDNSAndFakeIPEdgeCases(t *testing.T) {
	oldLevel := zerolog.GlobalLevel()
	t.Cleanup(func() { zerolog.SetGlobalLevel(oldLevel) })

	// setupLogging exercises every log level branch.
	for _, lvl := range []string{"trace", "debug", "info", "warn", "error", "fatal", "panic", "nolevel", "disabled", "unknown"} {
		cfg := constant.DefaultAppConfig
		cfg.LogLevel = lvl
		a := &App{}
		a.config.Store(&cfg)
		a.setupLogging()
	}
	zerolog.SetGlobalLevel(zerolog.DebugLevel)

	// fakePTR enabled vs disabled & dnsRequestHook (PTR + nil upstream response)
	a := queueApp(t, func(c *models.AppConfig) {
		c.DNSProxy.DisableFakePTR = false
	})
	a.dnsJournal = dnsJournal.New(2)
	a.dnsJournal.SetRecording(true)
	client := &net.UDPAddr{IP: net.ParseIP("192.168.1.5"), Port: 53000}

	ptrReq := new(dns.Msg)
	ptrReq.SetQuestion("1.0.0.127.in-addr.arpa.", dns.TypePTR)
	_, local, onResp, err := a.dnsRequestHook(client, *ptrReq, "udp")
	if err != nil || onResp != nil || local == nil || local.Rcode != dns.RcodeNameError {
		t.Fatalf("PTR dnsRequestHook = (%v, %v, %v)", local, onResp, err)
	}

	// Non-PTR request returns ResponseHook; passing nil records NO_RESPONSE.
	aReq := new(dns.Msg)
	aReq.SetQuestion("miss.example.", dns.TypeA)
	_, local, onResp, err = a.dnsRequestHook(client, *aReq, "udp")
	if err != nil || local != nil || onResp == nil {
		t.Fatalf("A dnsRequestHook = (%v, %v, %v)", local, onResp, err)
	}
	if mod, err := onResp(nil); mod != nil || err != nil {
		t.Fatalf("onResp(nil) = (%v, %v)", mod, err)
	}

	// DisableFakePTR=true does not synthesize NXDOMAIN.
	cfg := a.Config()
	cfg.DNSProxy.DisableFakePTR = true
	a.config.Store(&cfg)
	if fake := a.fakePTR(*ptrReq); fake != nil {
		t.Fatal("fakePTR returned reply when disabled")
	}

	// dnsRawRequestHook: delegates on debug log / journal / PTR, handles A at InfoLevel and skips empty NOERROR.
	aWire, err := aReq.Pack()
	if err != nil {
		t.Fatal(err)
	}
	ptrWire, err := ptrReq.Pack()
	if err != nil {
		t.Fatal(err)
	}
	prevLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(prevLevel) })

	if handled, _, _, err := a.dnsRawRequestHook(client, aWire, "udp"); handled || err != nil {
		t.Fatalf("journal enabled: handled=%v err=%v, want false, nil", handled, err)
	}
	a.dnsJournal.SetRecording(false)
	cfg = a.Config()
	cfg.DNSProxy.DisableFakePTR = false
	a.config.Store(&cfg)
	if handled, _, _, err := a.dnsRawRequestHook(client, ptrWire, "udp"); handled || err != nil {
		t.Fatalf("PTR query: handled=%v err=%v, want false, nil", handled, err)
	}
	handled, localWire, rawOnResp, err := a.dnsRawRequestHook(client, aWire, "udp")
	if !handled || localWire != nil || rawOnResp == nil || err != nil {
		t.Fatalf("A raw hook = (%v, %v, %v, %v)", handled, localWire, rawOnResp, err)
	}
	nodata := new(dns.Msg)
	nodata.SetReply(aReq)
	nodataWire, _ := nodata.Pack()
	if mod, err := rawOnResp(nodataWire); mod != nil || err != nil {
		t.Fatalf("NODATA raw response = (%v, %v), want nil, nil", mod, err)
	}
	if mod, err := rawOnResp(nil); mod != nil || err != nil {
		t.Fatalf("nil raw response = (%v, %v), want nil, nil", mod, err)
	}
	// Wire validation edge cases: QR=1 request, non-zero Opcode, QDCOUNT=0, truncated QNAME, overlong QNAME, QR=0 response.
	badReqQR := append([]byte(nil), aWire...)
	badReqQR[2] |= 0x80
	if handled, _, _, err := a.dnsRawRequestHook(client, badReqQR, "udp"); handled || err != nil {
		t.Fatalf("QR=1 request: handled=%v err=%v, want false, nil", handled, err)
	}
	badReqOpcode := append([]byte(nil), aWire...)
	badReqOpcode[2] |= 0x08
	if handled, _, _, err := a.dnsRawRequestHook(client, badReqOpcode, "udp"); handled || err != nil {
		t.Fatalf("Opcode!=0 request: handled=%v err=%v, want false, nil", handled, err)
	}
	badReqQD := append([]byte(nil), aWire...)
	badReqQD[5] = 0
	if handled, _, _, err := a.dnsRawRequestHook(client, badReqQD, "udp"); handled || err != nil {
		t.Fatalf("QDCOUNT=0 request: handled=%v err=%v, want false, nil", handled, err)
	}
	if handled, _, _, err := a.dnsRawRequestHook(client, aWire[:len(aWire)-2], "udp"); handled || err != nil {
		t.Fatalf("truncated request: handled=%v err=%v, want false, nil", handled, err)
	}
	overlongReq := make([]byte, 12, 12+5*60+5)
	overlongReq[5] = 1
	for range 5 {
		overlongReq = append(overlongReq, 59)
		overlongReq = append(overlongReq, make([]byte, 59)...)
	}
	overlongReq = append(overlongReq, 0, 0, 1, 0, 1)
	if handled, _, _, err := a.dnsRawRequestHook(client, overlongReq, "udp"); handled || err != nil {
		t.Fatalf("overlong QNAME request: handled=%v err=%v, want false, nil", handled, err)
	}
	// Truncated packet with QR=0, NOERROR, ANCOUNT=0 must NOT bypass Unpack.
	badRespQR0 := make([]byte, 13)
	badRespQR0[5] = 1  // QDCOUNT=1
	badRespQR0[12] = 5 // label claims 5 bytes with 0 remaining -> Unpack fails
	if _, err := rawOnResp(badRespQR0); err == nil {
		t.Fatal("QR=0 truncated response bypassed Unpack")
	}
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	if handled, _, _, err := a.dnsRawRequestHook(client, aWire, "udp"); handled || err != nil {
		t.Fatalf("debug enabled: handled=%v err=%v, want false, nil", handled, err)
	}
	zerolog.SetGlobalLevel(prevLevel)
	a.dnsJournal.SetRecording(true)

	// handleMessage edge cases: non-Success rcode, nil RR, malformed A/AAAA, CNAME with pre-cached target IP.
	router := &setRouter{routes: make(map[string]*setRoute)}
	a.routing.Store(routing.New(router, a.recordsCache))
	if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeDomain, "alias.example")); err != nil {
		t.Fatal(err)
	}
	a.recordsCache.AddAddress("target.example", net.IPv4(203, 0, 113, 5).To4(), 120)

	nx := new(dns.Msg)
	nx.Rcode = dns.RcodeNameError
	if m := a.handleMessage(*nx, nil, "udp"); m.valid {
		t.Error("handleMessage NXDOMAIN returned valid cache")
	}

	weird := new(dns.Msg)
	weird.SetQuestion("alias.example.", dns.TypeA)
	weird.Response = true
	weird.Answer = []dns.RR{
		nil,
		&dns.A{Hdr: dns.RR_Header{Name: "bad.example.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IP{1, 2}},
		&dns.AAAA{Hdr: dns.RR_Header{Name: "bad6.example.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60}, AAAA: net.IP{1, 2}},
		&dns.CNAME{Hdr: dns.RR_Header{Name: "alias.example.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60}, Target: "target.example."},
		&dns.AAAA{Hdr: dns.RR_Header{Name: "alias.example.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60}, AAAA: net.ParseIP("2001:db8::9")},
	}
	a.handleMessage(*weird, client, "udp")
	if !router.has(1, "203.0.113.5") {
		t.Fatalf("CNAME pre-cached address not routed: %+v", router.routes)
	}

	// FakeIP: withoutAddrHints strips ipv4hint/ipv6hint from HTTPS and SVCB, and failing NAT falls back to real IP.
	fa, _ := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeAll})
	httpsRR, err := dns.NewRR(`svc.example. 60 IN HTTPS 1 . alpn="h2" ipv4hint=93.184.216.34 ipv6hint=2606:2800:220:1:248:1893:25c8:1946`)
	if err != nil {
		t.Fatal(err)
	}
	svcbRR, err := dns.NewRR(`svc.example. 60 IN SVCB 1 . ipv4hint=93.184.216.34`)
	if err != nil {
		t.Fatal(err)
	}
	if stripped := fa.withoutAddrHints(httpsRR, []string{"svc.example"}); stripped == nil || strings.Contains(stripped.String(), "ipv4hint") || strings.Contains(stripped.String(), "ipv6hint") {
		t.Fatalf("HTTPS hints not stripped: %v", stripped)
	}
	if stripped := fa.withoutAddrHints(svcbRR, []string{"svc.example"}); stripped == nil || strings.Contains(stripped.String(), "ipv4hint") {
		t.Fatalf("SVCB hints not stripped: %v", stripped)
	}
	if stripped := fa.withoutAddrHints(&dns.TXT{Txt: []string{"hi"}}, []string{"svc.example"}); stripped != nil {
		t.Fatalf("non-SVCB stripped: %v", stripped)
	}
	// Failing NAT in fakeIP.Assign falls back to real address without losing DNS answer.
	fa.fakeIP = fakeIP.New([]netip.Prefix{netip.MustParsePrefix("198.19.0.0/16")}, failingNAT{})
	ips := ask(t, fa, response(t, "fallback.example", dns.TypeA, "fallback.example. 60 IN A 93.184.216.34"))
	if len(ips) != 1 || ips[0] != "93.184.216.34" {
		t.Fatalf("NAT failure fallback ips = %v, want [93.184.216.34]", ips)
	}

	// recordAddr malformed AAAA
	if _, ok := recordAddr(&dns.AAAA{AAAA: []byte{1, 2, 3}}); ok {
		t.Error("recordAddr accepted 3-byte AAAA")
	}

	// newDNSProxy builds proxy with configured upstream
	proxy := a.newDNSProxy()
	if proxy == nil || proxy.RequestHook == nil {
		t.Fatal("newDNSProxy returned invalid proxy")
	}
	_ = proxy.Close()
}

func TestNetlinkHandlersAndWatchUpdatesFailureRetry(t *testing.T) {
	a := &App{}
	events := newInterfaceEvents()

	// handleLink: RTM_NEWLINK down is ignored, up is queued, RTM_DELLINK ignored.
	downLink := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "wg0", Flags: 0}}
	upLink := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "wg0", Flags: net.FlagUp}}
	a.handleLink(events, netlink.LinkUpdate{Header: unix.NlMsghdr{Type: unix.RTM_NEWLINK}, Link: downLink})
	if links, _ := events.take(); len(links) != 0 {
		t.Fatalf("down link was queued: %v", links)
	}
	a.handleLink(events, netlink.LinkUpdate{Header: unix.NlMsghdr{Type: unix.RTM_NEWLINK}, Link: upLink})
	if links, _ := events.take(); len(links) != 1 {
		t.Fatalf("up link was not queued: %v", links)
	}
	a.handleLink(events, netlink.LinkUpdate{Header: unix.NlMsghdr{Type: unix.RTM_DELLINK}, Link: upLink})

	// handleAddr: NewAddr=false triggers onRemove; NewAddr=true with bogus LinkIndex logs and returns safely.
	var removed atomic.Int32
	a.handleAddr(events, netlink.AddrUpdate{NewAddr: false}, func() { removed.Add(1) })
	if removed.Load() != 1 {
		t.Fatal("onRemove not called on addr deletion")
	}
	a.handleAddr(events, netlink.AddrUpdate{NewAddr: true, LinkIndex: 999999}, nil)

	// watchUpdates retries failed subscribe and exits on ctx cancel during resubscribe loop.
	oldDelay := netlinkResubscribeDelay
	netlinkResubscribeDelay = time.Millisecond
	t.Cleanup(func() { netlinkResubscribeDelay = oldDelay })

	ctx, cancel := context.WithCancel(context.Background())
	first, firstDone := make(chan int), make(chan struct{})
	close(first)
	attempts := 0
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		watchUpdates(ctx, first, firstDone,
			func() (chan int, chan struct{}, error) {
				attempts++
				if attempts >= 2 {
					cancel()
				}
				return nil, nil, errors.New("subscribe failed")
			},
			func(int) {},
			func() { t.Error("resubscribed should not run when subscribe never succeeds") })
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("watchUpdates did not stop on cancel during resubscribe")
	}
	if attempts < 2 {
		t.Fatalf("subscribe attempts = %d, want >= 2", attempts)
	}
}

func TestSubscriptionSyncAdditionalErrorPaths(t *testing.T) {
	// StartSubscriptionAutoUpdate with nil receiver is safe no-op.
	var nilApp *App
	nilApp.StartSubscriptionAutoUpdate(context.Background())

	a := &App{}
	sid := intID.ID{0x11, 0x22, 0x33, 0x44}
	// Unknown ID -> ErrSubscriptionNotFound
	if _, _, err := a.SyncSubscriptionByID(context.Background(), sid, time.Now(), "", nil); !errors.Is(err, app.ErrSubscriptionNotFound) {
		t.Fatalf("unknown ID = %v", err)
	}
	// Empty URL -> ErrSubscriptionInvalid
	if err := a.AddSubscription(&models.Subscription{ID: sid, Priority: models.DefaultSubscriptionPriority}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.SyncSubscriptionByID(context.Background(), sid, time.Now(), "", nil); !errors.Is(err, app.ErrSubscriptionInvalid) {
		t.Fatalf("empty URL = %v", err)
	}
	// Bad URL scheme -> ErrSubscriptionFetch
	if _, _, err := a.SyncSubscriptionByID(context.Background(), sid, time.Now(), "ftp://bad", nil); !errors.Is(err, app.ErrSubscriptionFetch) {
		t.Fatalf("bad URL = %v", err)
	}

	// Subscription deleted during SyncSubscriptionByID -> ErrSubscriptionNotFound
	fetched := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(fetched)
		<-release
		_, _ = w.Write([]byte("example.com\n"))
	}))
	defer srv.Close()

	if err := a.ReplaceSubscriptions([]*models.Subscription{{
		ID:       sid,
		URL:      srv.URL,
		Enable:   true,
		Interval: 60,
		Priority: models.DefaultSubscriptionPriority,
	}}); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		_, _, err := a.SyncSubscriptionByID(context.Background(), sid, time.Now(), "", nil)
		errCh <- err
	}()
	<-fetched
	_, _ = a.RemoveSubscriptionByID(sid)
	close(release)
	if err := <-errCh; !errors.Is(err, app.ErrSubscriptionNotFound) {
		t.Fatalf("deleted during fetch = %v, want ErrSubscriptionNotFound", err)
	}

	// StartSubscriptionAutoUpdate runs initial sync and stops cleanly on ctx cancel.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	if err := a.ReplaceSubscriptions([]*models.Subscription{{
		ID:       sid,
		URL:      failSrv.URL,
		Enable:   true,
		Interval: 60,
		Priority: models.DefaultSubscriptionPriority,
	}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.StartSubscriptionAutoUpdate(ctx)
	// syncDueSubscriptions with failing HTTP server continues gracefully.
	if changed, err := a.syncDueSubscriptions(context.Background(), time.Now()); changed || err != nil {
		t.Fatalf("syncDueSubscriptions fetch failure = (%v, %v)", changed, err)
	}
}
