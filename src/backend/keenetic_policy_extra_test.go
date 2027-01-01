//go:build testing && entware_kn

package magitrickle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"magitrickle/app"
	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
)

func TestKeeneticPolicyErrorsAndRecovery(t *testing.T) {
	restoreDelay := iptables.SetCommitRetryDelay(0)
	t.Cleanup(restoreDelay)

	origDir, origFile := cfgFolderLocation, cfgFileLocation
	t.Cleanup(func() {
		cfgFolderLocation, cfgFileLocation = origDir, origFile
	})
	dir := t.TempDir()
	cfgFolderLocation = filepath.Join(dir, "state")
	cfgFileLocation = filepath.Join(cfgFolderLocation, "config.yaml")

	fe := &failingExec{FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4)}
	ipt := iptables.NewIPTables(fe)
	for _, tc := range [][2]string{
		{"filter", "FORWARD"},
		{"mangle", "PREROUTING"},
		{"mangle", "POSTROUTING"},
		{"nat", "PREROUTING"},
		{"nat", "POSTROUTING"},
	} {
		_ = ipt.RegisterChainPatch(tc[0], tc[1])
	}

	nh := &netfilterTools.Helper{ChainPrefix: "MT_", IpsetPrefix: "mt_", IPTables4: ipt}
	router := nh.Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	queue := nh.DNSQueue("DNSQ", 3553)
	if err := queue.Enable(); err != nil {
		t.Fatal(err)
	}
	pr := nh.PortRemap("DNSOR", 53, 3553, nil)
	if err := pr.Enable(); err != nil {
		t.Fatal(err)
	}

	var policies []models.KeeneticPolicy
	policies = []models.KeeneticPolicy{{ID: "Policy0", Name: "VPN", Mark: 0x100, Available: true}}

	a := &App{
		nfHelper:     nh,
		router:       router,
		dnsQueue:     queue,
		dnsOverrider: pr,
	}
	cfg := constant.DefaultAppConfig
	a.config.Store(&cfg)
	a.configLoaded.Store(true)
	a.keeneticPolicy.fetchFunc = func(context.Context) ([]models.KeeneticPolicy, error) {
		return policies, nil
	}

	var retries atomic.Int32
	a.initKeeneticPolicyForStart(func() { retries.Add(1) })

	// 1. SetKeeneticPolicy when SaveConfig succeeds but iptables commit fails returns NETFILTER_APPLY_FAILED.
	fe.fail.Store(true)
	status, err := a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled: true, PolicyID: "Policy0", Mode: models.KeeneticPolicyModeInclude,
	})
	var applyErr *app.KeeneticPolicyApplyError
	if !errors.As(err, &applyErr) || applyErr.Code != app.KeeneticPolicyErrCodeNetfilter {
		t.Fatalf("err = %v, want NETFILTER_APPLY_FAILED", err)
	}
	if status.Runtime.State != models.KeeneticPolicyStateError {
		t.Fatalf("status = %+v, want error", status)
	}

	// 2. syncKeeneticPolicy recovers once iptables works again.
	fe.fail.Store(false)
	a.syncKeeneticPolicy(context.Background(), false)
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateReady {
		t.Fatalf("after recovery status = %+v, want ready", st)
	}

	// 3. onRouterMarksChanged failure sets applyErr and triggers requestRetry.
	fe.fail.Store(true)
	a.onRouterMarksChanged([]uint32{0x4d616769})
	if retries.Load() == 0 {
		t.Error("onRouterMarksChanged error did not trigger requestRetry")
	}
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateError {
		t.Fatalf("status after marks failure = %+v, want error", st)
	}
	fe.fail.Store(false)
	a.syncKeeneticPolicy(context.Background(), false)
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateReady {
		t.Fatalf("status after marks recovery = %+v, want ready", st)
	}

	// 4. refreshPolicyLocalAddrs failure while policy is disabled must NOT poison policy status into error.
	if _, err := a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled: false, PolicyID: "Policy0", Mode: models.KeeneticPolicyModeInclude,
	}); err != nil {
		t.Fatalf("disable policy: %v", err)
	}
	a.refreshPolicyLocalAddrs()
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateDisabled {
		t.Fatalf("disabled policy status = %+v, want disabled", st)
	}

	// 5. syncKeeneticPolicy when policy is disabled concurrently while RCI request is in flight.
	inFlight := make(chan struct{})
	release := make(chan struct{})
	a.keeneticPolicy.fetchFunc = func(context.Context) ([]models.KeeneticPolicy, error) {
		close(inFlight)
		<-release
		return policies, nil
	}
	c := a.Config()
	c.KeeneticPolicy = models.AppConfigKeeneticPolicy{Enabled: true, PolicyID: "Policy0", Mode: models.KeeneticPolicyModeInclude}
	a.config.Store(&c)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.syncKeeneticPolicy(context.Background(), true)
	}()
	<-inFlight
	cOff := a.Config()
	cOff.KeeneticPolicy.Enabled = false
	a.config.Store(&cOff)
	close(release)
	<-done

	// 6. RCI token wrappers, KeeneticPolicyApplyError.Error(), resolvePolicyEntry skip,
	// unknown-state ReasonRCI, requestKeeneticPolicySync retry trigger, syncKeeneticPolicy apply error,
	// and refreshPolicyLocalAddrs error while Enabled=true.
	if got := (&app.KeeneticPolicyApplyError{Err: errors.New("nf boom")}).Error(); got != "nf boom" {
		t.Fatalf("KeeneticPolicyApplyError.Error() = %q", got)
	}
	res, mark := resolvePolicyEntry([]models.KeeneticPolicy{
		{ID: "Other", Mark: 0x200, Available: true},
		{ID: "Policy0", Mark: 0x100, Available: true},
	}, "Policy0")
	if res != keeneticPolicyResolved || mark != 0x100 {
		t.Fatalf("resolvePolicyEntry = (%v, 0x%x)", res, mark)
	}

	cOn := a.Config()
	cOn.KeeneticPolicy = models.AppConfigKeeneticPolicy{Enabled: true, PolicyID: "Policy0", Mode: models.KeeneticPolicyModeInclude}
	a.config.Store(&cOn)
	a.keeneticPolicy.mu.Lock()
	a.keeneticPolicy.resolution = keeneticPolicyUnknown
	a.keeneticPolicy.applyErr = nil
	a.keeneticPolicy.mu.Unlock()
	if st := a.KeeneticPolicyStatus(); st.Runtime.Reason != models.KeeneticPolicyReasonRCI {
		t.Fatalf("unknown state reason = %q, want %q", st.Runtime.Reason, models.KeeneticPolicyReasonRCI)
	}

	beforeRetries := retries.Load()
	a.requestKeeneticPolicySync()
	if retries.Load() != beforeRetries+1 {
		t.Fatal("requestKeeneticPolicySync did not invoke requestRetry")
	}

	// ForceCommitIPTables triggers Keenetic policy sync only on "mangle" or empty table,
	// not on "raw", "filter", "nat", or "raw_out".
	_ = ipt.SetChain("raw_out", "MT_EGRESS", [][]string{{"-j", "RETURN"}})
	for _, table := range []string{"raw", "filter", "nat", "raw_out"} {
		a.keeneticPolicy.syncRequested.Store(false)
		if err := a.ForceCommitIPTables("iptables", table); err != nil {
			t.Fatalf("ForceCommitIPTables(iptables, %s) = %v", table, err)
		}
		if a.keeneticPolicy.syncRequested.Load() {
			t.Fatalf("table %q unexpectedly requested keenetic policy sync", table)
		}
	}
	for _, table := range []string{"mangle", ""} {
		a.keeneticPolicy.syncRequested.Store(false)
		if err := a.ForceCommitIPTables("iptables", table); err != nil {
			t.Fatalf("ForceCommitIPTables(iptables, %q) = %v", table, err)
		}
		if !a.keeneticPolicy.syncRequested.Load() {
			t.Fatalf("table %q did not request keenetic policy sync", table)
		}
	}

	// syncKeeneticPolicy logs apply error when iptables fails.
	a.keeneticPolicy.fetchFunc = func(context.Context) ([]models.KeeneticPolicy, error) { return policies, nil }
	fe.fail.Store(true)
	a.syncKeeneticPolicy(context.Background(), true)
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateError {
		t.Fatalf("status after sync apply fail = %+v, want error", st)
	}

	// refreshPolicyLocalAddrs sets applyErr when Enabled=true and RefreshPolicy fails.
	a.keeneticPolicy.mu.Lock()
	a.keeneticPolicy.applyErr = nil
	a.keeneticPolicy.mu.Unlock()
	a.refreshPolicyLocalAddrs()
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateError {
		t.Fatalf("status after refreshPolicyLocalAddrs fail = %+v, want error", st)
	}
	fe.fail.Store(false)

	// RCI token wrappers.
	if err := a.SetKeeneticRCIToken(""); !errors.Is(err, app.ErrKeeneticRCITokenInvalid) {
		t.Fatalf("SetKeeneticRCIToken empty = %v", err)
	}
	_ = a.HasKeeneticRCIToken()
	if err := a.DeleteKeeneticRCIToken(); err != nil && !os.IsPermission(err) {
		t.Errorf("DeleteKeeneticRCIToken = %v", err)
	}
}
