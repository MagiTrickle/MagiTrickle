package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestKeeneticPolicyNotExposedOnOpenWrt verifies that non-entware_kn builds do not
// register Keenetic policy endpoints and still start cleanly when config.yaml contains
// a keeneticPolicy block (for example, after copying a config from a Keenetic router).
func TestKeeneticPolicyNotExposedOnOpenWrt(t *testing.T) {
	requireOpenWrt(t)
	StartDaemon(t, DaemonConfig{
		KeeneticPolicy: "{enabled: true, policyId: Policy0, mode: include}",
	})

	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/keenetic/policies"},
		{http.MethodGet, "/keenetic/policy"},
		{http.MethodPut, "/keenetic/policy"},
		{http.MethodGet, "/keenetic/token"},
		{http.MethodPut, "/keenetic/token"},
		{http.MethodDelete, "/keenetic/token"},
	} {
		if got := api.Status(t, tc.method, tc.path, nil); got != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 on openwrt build", tc.method, tc.path, got)
		}
	}
}

func TestKeeneticPolicyFiltering(t *testing.T) {
	requireKeenetic(t)

	const (
		policyID   = "Policy0"
		policyDesc = "E2E-VPN"
	)
	rt.MustRun(t, "ndmc -c 'ip policy "+policyID+"'")
	rt.MustRun(t, "ndmc -c 'ip policy "+policyID+" description "+policyDesc+"'")
	rt.Run("ndmc -c 'ip policy " + policyID + " permit global ISP'")
	t.Cleanup(func() {
		rt.Run("ndmc -c 'no ip policy " + policyID + "'")
	})

	StartDaemon(t, DaemonConfig{ShowAll: true})
	api.CreateGroup(t, Group{Name: "kn-policy", Interface: wan, Enable: ptr(true)})

	type policyItem struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Available bool   `json:"available"`
	}
	var policiesRes struct {
		Policies []policyItem `json:"policies"`
	}
	WaitFor(t, 10*time.Second, "Keenetic RCI policy "+policyID, func() bool {
		c, body, err := api.Do("GET", "/keenetic/policies", nil)
		if err != nil || c != http.StatusOK || json.Unmarshal(body, &policiesRes) != nil {
			return false
		}
		for _, p := range policiesRes.Policies {
			if p.ID == policyID && p.Available {
				return true
			}
		}
		return false
	})
	found := false
	for _, p := range policiesRes.Policies {
		if p.ID == policyID {
			found = true
			if p.Name != policyDesc || !p.Available {
				t.Errorf("policy %s = %+v, want name=%q available=true", policyID, p, policyDesc)
			}
		}
	}
	if !found {
		t.Fatalf("policy %s not listed: %+v", policyID, policiesRes.Policies)
	}

	type policyStatus struct {
		Settings struct {
			Enabled  bool   `json:"enabled"`
			PolicyID string `json:"policy_id"`
			Mode     string `json:"mode"`
		} `json:"settings"`
		Runtime struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"runtime"`
	}

	var st policyStatus
	api.OK(t, "GET", "/keenetic/policy", nil, &st)
	if st.Settings.Enabled || st.Runtime.State != "disabled" {
		t.Fatalf("initial policy status = %+v, want disabled", st)
	}

	// Include mode: both MT_ROUTING (mangle) and MT_DNSOR (nat) must guard with negated policy mark.
	api.OK(t, "PUT", "/keenetic/policy", map[string]any{
		"enabled":   true,
		"policy_id": policyID,
		"mode":      "include",
	}, &st)
	if !st.Settings.Enabled || st.Settings.PolicyID != policyID || st.Settings.Mode != "include" || st.Runtime.State != "ready" {
		t.Fatalf("include policy status = %+v, want enabled/ready", st)
	}
	s := snapshot(t)
	if !containsLine(s.mangle4, "-A MT_ROUTING -m mark ! --mark ") || !containsLine(s.mangle4, "/0xfffffff -j RETURN") {
		t.Errorf("include mode missing negated mark guard in mangle MT_ROUTING:\n%s", strings.Join(s.mangle4, "\n"))
	}
	if !containsLine(s.nat4, "-A MT_DNSOR -m mark ! --mark ") || !containsLine(s.nat4, "/0xfffffff -j RETURN") {
		t.Errorf("include mode missing negated mark guard in nat MT_DNSOR:\n%s", strings.Join(s.nat4, "\n"))
	}
	if cfg := rt.MustRun(t, "cat "+configPath); !strings.Contains(cfg, "policyId: "+policyID) {
		t.Errorf("keeneticPolicy not persisted to config.yaml:\n%s", cfg)
	}

	// Exclude mode: guard flips to positive mark match.
	api.OK(t, "PUT", "/keenetic/policy", map[string]any{
		"enabled":   true,
		"policy_id": policyID,
		"mode":      "exclude",
	}, &st)
	if !st.Settings.Enabled || st.Settings.Mode != "exclude" || st.Runtime.State != "ready" {
		t.Fatalf("exclude policy status = %+v, want enabled/exclude/ready", st)
	}
	s = snapshot(t)
	if !containsLine(s.mangle4, "-A MT_ROUTING -m mark --mark ") || containsLine(s.mangle4, "-m mark ! --mark ") {
		t.Errorf("exclude mode mark guard wrong in mangle MT_ROUTING:\n%s", strings.Join(s.mangle4, "\n"))
	}
	if !containsLine(s.nat4, "-A MT_DNSOR -m mark --mark ") || containsLine(s.nat4, "-m mark ! --mark ") {
		t.Errorf("exclude mode mark guard wrong in nat MT_DNSOR:\n%s", strings.Join(s.nat4, "\n"))
	}

	// Disable mode: guards are removed.
	api.OK(t, "PUT", "/keenetic/policy", map[string]any{
		"enabled":   false,
		"policy_id": policyID,
		"mode":      "include",
	}, &st)
	if st.Settings.Enabled || st.Runtime.State != "disabled" {
		t.Fatalf("disabled policy status = %+v, want disabled", st)
	}
	s = snapshot(t)
	if containsLine(s.mangle4, "/0xfffffff -j RETURN") || containsLine(s.nat4, "/0xfffffff -j RETURN") {
		t.Errorf("policy mark guards left after disable:\nmangle4=%v\nnat4=%v", s.mangle4, s.nat4)
	}
}

func TestKeeneticRCIAuthToken(t *testing.T) {
	requireKeenetic(t)

	tokenPath := stateDir + "/keenetic-rci.token"
	rt.Run("rm -f " + tokenPath)
	t.Cleanup(func() { rt.Run("rm -f " + tokenPath) })

	StartDaemon(t, DaemonConfig{ShowAll: true})

	var tokRes struct {
		Configured bool `json:"configured"`
	}
	api.OK(t, "GET", "/keenetic/token", nil, &tokRes)
	if tokRes.Configured {
		t.Fatalf("token configured before PUT: %+v", tokRes)
	}

	if code := api.Status(t, "PUT", "/keenetic/token", map[string]string{"token": "bad token"}); code != http.StatusBadRequest {
		t.Errorf("invalid token PUT = %d, want 400", code)
	}

	api.OK(t, "PUT", "/keenetic/token", map[string]string{"token": "e2e-test-token"}, &tokRes)
	if !tokRes.Configured {
		t.Fatalf("token not configured after PUT: %+v", tokRes)
	}
	if ls := rt.MustRun(t, "ls -l "+tokenPath); !strings.HasPrefix(ls, "-rw-------") {
		t.Errorf("token file mode = %q, want 0600", ls)
	}

	// Token persists on disk across restarts.
	Restart(t)
	api.OK(t, "GET", "/keenetic/token", nil, &tokRes)
	if !tokRes.Configured {
		t.Errorf("token not preserved across restart")
	}

	api.OK(t, "DELETE", "/keenetic/token", nil, &tokRes)
	if tokRes.Configured {
		t.Errorf("token still configured after DELETE")
	}
	if _, err := rt.Run("test -e " + tokenPath); err == nil {
		t.Errorf("token file still exists after DELETE")
	}
}

func TestKeeneticRawOutGuard(t *testing.T) {
	requireKeenetic(t)

	d := StartDaemon(t, DaemonConfig{ShowAll: true})
	if _, err := rt.Run("iptables-save -t raw_out >/dev/null 2>&1"); err != nil {
		t.Skip("raw_out table not available on this Keenetic kernel")
	}

	lowPrio := 100
	highPrio := 200
	low := api.CreateGroup(t, Group{Name: "rawout-low", Interface: wan, Enable: ptr(true), Priority: &lowPrio})
	high := api.CreateGroup(t, Group{Name: "rawout-high", Interface: "blackhole", Enable: ptr(true), Priority: &highPrio})

	lowSet := ipsetName(low.ID, false)
	highSet := ipsetName(high.ID, false)
	WaitFor(t, 5*time.Second, "raw_out MT_ROUTING rules", func() bool {
		lines := mtRules(t, "raw_out", false)
		return containsLine(lines, lowSet) && containsLine(lines, highSet)
	})

	lines := mtRules(t, "raw_out", false)
	if !containsLine(lines, "-A POSTROUTING ! -o lo -j MT_ROUTING") {
		t.Errorf("raw_out POSTROUTING hook missing:\n%s", strings.Join(lines, "\n"))
	}
	if !containsLine(lines, "-A MT_ROUTING -m conntrack --ctdir REPLY -j RETURN") {
		t.Errorf("raw_out REPLY guard missing:\n%s", strings.Join(lines, "\n"))
	}
	if !containsLine(lines, "--ctorigsrc 192.168.1.1") {
		t.Errorf("raw_out local router ctorigsrc guard missing:\n%s", strings.Join(lines, "\n"))
	}

	// Higher-priority group (blackhole) must be checked before lower-priority group (wan).
	highIdx, lowIdx := -1, -1
	for i, l := range lines {
		if highIdx == -1 && strings.Contains(l, highSet) {
			highIdx = i
		}
		if lowIdx == -1 && strings.Contains(l, lowSet) {
			lowIdx = i
		}
	}
	if highIdx < 0 || lowIdx < 0 || highIdx >= lowIdx {
		t.Errorf("raw_out priority order wrong (high=%d, low=%d):\n%s", highIdx, lowIdx, strings.Join(lines, "\n"))
	}

	// Graceful shutdown must completely clean up raw_out.
	if err := d.Stop(15 * time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if left := mtRules(t, "raw_out", false); len(left) != 0 {
		t.Errorf("raw_out leftovers after SIGTERM:\n%s", strings.Join(left, "\n"))
	}
}
