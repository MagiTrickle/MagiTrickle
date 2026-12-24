//go:build testing && entware_kn

package magitrickle

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"magitrickle/app"
	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
)

func newPolicyTestApp(t *testing.T, fetch func(context.Context) ([]models.KeeneticPolicy, error)) (*App, *iptables.FakeIPTables) {
	t.Helper()
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	ipt := iptables.NewIPTables(fake)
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

	a := &App{
		nfHelper: nh,
		router:   router,
		dnsQueue: queue,
	}
	defaults := constant.DefaultAppConfig
	a.config.Store(&defaults)
	a.keeneticPolicy.fetchFunc = fetch
	return a, fake
}

func TestKeeneticPolicyLifecycleAndD79Retention(t *testing.T) {
	var (
		policies   []models.KeeneticPolicy
		fetchErr   error
		fetchCount int
	)
	a, fake := newPolicyTestApp(t, func(context.Context) ([]models.KeeneticPolicy, error) {
		fetchCount++
		return policies, fetchErr
	})
	// Note: configLoaded is false, so SaveConfig returns PERSISTENCE_FAILED while in-memory + netfilter apply succeeds.
	policies = []models.KeeneticPolicy{
		{ID: "Policy0", Name: "VPN", Mark: 0xffffd00, Available: true},
	}

	// 1. Enable with resolved policy -> applies to Router & DNSQueue; SaveConfig fails because configLoaded=false.
	status, err := a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled:  true,
		PolicyID: "Policy0",
		Mode:     models.KeeneticPolicyModeInclude,
	})
	var applyErr *app.KeeneticPolicyApplyError
	if !errors.As(err, &applyErr) || applyErr.Code != app.KeeneticPolicyErrCodePersistence {
		t.Fatalf("err = %v, want PERSISTENCE_FAILED", err)
	}
	if status.Runtime.State != models.KeeneticPolicyStateReady {
		t.Fatalf("runtime = %+v, want ready", status.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ")[0]; !reflect.DeepEqual(got, []string{"-m", "connmark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("MT_DNSQ guard = %v", got)
	}

	// 1b. Steady state: periodic retry tick (force=false) must NOT query RCI.
	beforeSteady := fetchCount
	a.syncKeeneticPolicy(context.Background(), false)
	if fetchCount != beforeSteady {
		t.Fatalf("steady-state sync called RCI %d times, want 0", fetchCount-beforeSteady)
	}

	// 2. Transient RCI error (D-79) after netfilter.d request: MUST retain resolved mark and ready state.
	fetchErr = errors.New("connection refused")
	a.requestKeeneticPolicySync()
	a.syncKeeneticPolicy(context.Background(), false)
	if fetchCount != beforeSteady+1 {
		t.Fatalf("requested sync called RCI %d times, want 1", fetchCount-beforeSteady)
	}
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateReady {
		t.Fatalf("after RCI error state = %+v, want ready", st.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ")[0]; !reflect.DeepEqual(got, []string{"-m", "connmark", "!", "--mark", "0xffffd00/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("MT_DNSQ guard changed after RCI error: %v", got)
	}

	// 3. Validated RCI response with changed mark updates netfilter immediately.
	fetchErr = nil
	policies = []models.KeeneticPolicy{
		{ID: "Policy0", Name: "VPN", Mark: 0xffffd05, Available: true},
	}
	a.requestKeeneticPolicySync()
	a.syncKeeneticPolicy(context.Background(), false)
	if got := fake.GetRules("mangle", "MT_DNSQ")[0]; !reflect.DeepEqual(got, []string{"-m", "connmark", "!", "--mark", "0xffffd05/0xfffffff", "-j", "RETURN"}) {
		t.Fatalf("MT_DNSQ guard after mark change = %v", got)
	}

	// 4. Validated RCI response with absent policy in include mode closes scope.
	policies = nil
	a.syncKeeneticPolicy(context.Background(), true)
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateUnavailable || st.Runtime.Reason != models.KeeneticPolicyReasonNotFound {
		t.Fatalf("after deletion state = %+v, want unavailable/POLICY_NOT_FOUND", st.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("MT_DNSQ closed = %v", got)
	}

	// 5. Switch to exclude with absent policy -> opens scope to All (no mark guard on DNSQ), status still unavailable/POLICY_NOT_FOUND.
	status, _ = a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled:  true,
		PolicyID: "Policy0",
		Mode:     models.KeeneticPolicyModeExclude,
	})
	if status.Runtime.State != models.KeeneticPolicyStateUnavailable || status.Runtime.Reason != models.KeeneticPolicyReasonNotFound {
		t.Fatalf("exclude absent status = %+v", status.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); len(got) != 4 {
		t.Fatalf("exclude absent MT_DNSQ len = %d, want 4 (all clients)", len(got))
	}

	// 6. Unmarked policy in exclude mode MUST stay closed! Unresolved policy DOES retry on force=false tick.
	policies = []models.KeeneticPolicy{
		{ID: "Policy0", Name: "VPN", Available: false},
	}
	a.syncKeeneticPolicy(context.Background(), false)
	if st := a.KeeneticPolicyStatus(); st.Runtime.State != models.KeeneticPolicyStateUnavailable || st.Runtime.Reason != models.KeeneticPolicyReasonUnavailable {
		t.Fatalf("unmarked status = %+v", st.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("unmarked exclude MT_DNSQ = %v, want closed", got)
	}

	// 7. Disabling works even when RCI is unavailable!
	fetchErr = errors.New("rci down")
	status, _ = a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled:  false,
		PolicyID: "Policy0",
		Mode:     models.KeeneticPolicyModeExclude,
	})
	if status.Runtime.State != models.KeeneticPolicyStateDisabled {
		t.Fatalf("disabled status = %+v", status.Runtime)
	}
	if got := fake.GetRules("mangle", "MT_DNSQ"); len(got) != 4 {
		t.Fatalf("disabled MT_DNSQ len = %d, want 4", len(got))
	}

	// 8. Re-enabling while RCI is down returns ErrKeeneticRCIUnavailable and does NOT change active setting.
	_, err = a.SetKeeneticPolicy(context.Background(), models.AppConfigKeeneticPolicy{
		Enabled:  true,
		PolicyID: "Policy0",
		Mode:     models.KeeneticPolicyModeInclude,
	})
	if !errors.Is(err, app.ErrKeeneticRCIUnavailable) {
		t.Fatalf("enable while RCI down err = %v, want ErrKeeneticRCIUnavailable", err)
	}
	if a.cfg().KeeneticPolicy.Enabled {
		t.Fatal("failed enable mutated running config")
	}
}
