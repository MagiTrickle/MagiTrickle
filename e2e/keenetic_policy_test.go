package e2e

import (
	"encoding/json"
	"net/http"
	"regexp"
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

	// Clearing token via PUT with empty string removes the file.
	api.OK(t, "PUT", "/keenetic/token", map[string]string{"token": ""}, &tokRes)
	if tokRes.Configured {
		t.Errorf("token still configured after empty PUT")
	}
	if _, err := rt.Run("test -e " + tokenPath); err == nil {
		t.Errorf("token file still exists after empty PUT")
	}

	// Re-store token and verify it persists on disk across restarts.
	api.OK(t, "PUT", "/keenetic/token", map[string]string{"token": "e2e-test-token"}, &tokRes)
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

	const policyID = "Policy0"
	rt.MustRun(t, "ndmc -c 'ip policy "+policyID+"'")
	rt.Run("ndmc -c 'ip policy " + policyID + " permit global ISP'")
	t.Cleanup(func() {
		rt.Run("ndmc -c 'no ip policy " + policyID + "'")
	})

	if vethSupported {
		fakeIPNetwork(t)
	}
	d := StartDaemon(t, DaemonConfig{ShowAll: true})
	if _, err := rt.Run("iptables-save -t raw_out >/dev/null 2>&1"); err != nil {
		t.Skip("raw_out table not available on this Keenetic kernel")
	}

	vpnIface := wan
	if vethSupported {
		vpnIface = "mtvpn0"
	}
	lowPrio := 100
	highPrio := 200
	low := api.CreateGroup(t, Group{
		Name: "rawout-low", Interface: vpnIface, Enable: ptr(true), Priority: &lowPrio,
		Rules: &[]Rule{{Type: "subnet", Rule: cdnAddr4, Enable: true}},
	})
	high := api.CreateGroup(t, Group{
		Name: "rawout-high", Interface: "blackhole", Enable: ptr(true), Priority: &highPrio,
		Rules: &[]Rule{{Type: "subnet", Rule: "203.0.113.201", Enable: true}},
	})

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

	// Higher-priority group (blackhole) must be checked before lower-priority group.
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

	// Verify include mode: raw_out guards included clients during an NDM mangle rebuild window
	// (when MT_ROUTING disappears from mangle PREROUTING while NDM's policy mark stays active)
	// and does not block excluded clients.
	var policiesRes struct {
		Policies []struct {
			ID        string `json:"id"`
			Available bool   `json:"available"`
		} `json:"policies"`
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

	api.OK(t, "PUT", "/keenetic/policy", map[string]any{
		"enabled":   true,
		"policy_id": policyID,
		"mode":      "include",
	}, nil)

	lines = mtRules(t, "raw_out", false)
	policyMarkRe := regexp.MustCompile(`--mark (0x[0-9a-fA-F]+)/0xfffffff -j DROP`)
	var policyMark string
	for _, l := range lines {
		if m := policyMarkRe.FindStringSubmatch(l); m != nil {
			policyMark = m[1]
			break
		}
	}
	if policyMark == "" {
		t.Fatalf("include mode missing policy-mark DROP in raw_out:\n%s", strings.Join(lines, "\n"))
	}

	if vethSupported {
		// Excluded (unmarked) client reaches cdnAddr4 directly without being dropped by raw_out.
		if got := askCDN(cdnAddr4); got != answerOf("mtdir1", cdnAddr4) {
			t.Errorf("excluded client in include mode = %q, want direct %q", got, answerOf("mtdir1", cdnAddr4))
		}

		// Simulate Keenetic's _NDM_HOTSPOT_PREROUTING_MANGL marking the included client with policyMark.
		// Route policyMark-tagged test packets through table main (254) instead of Policy0's table
		// (which routes via ISP, not mtdir0), so a non-dropped policy-marked packet reaches mtdir1.
		policyRuleFwd := "pref 1 fwmark " + policyMark + "/0xfffffff to " + cdnAddr4 + "/32 lookup 254"
		policyRuleRev := "pref 2 fwmark " + policyMark + "/0xfffffff to 198.18.1.0/24 lookup 254"
		rt.MustRun(t, "ip rule add "+policyRuleFwd+" && ip rule add "+policyRuleRev)
		t.Cleanup(func() {
			rt.Run("ip rule del " + policyRuleFwd + "; ip rule del " + policyRuleRev)
		})

		markRule := "PREROUTING 1 -i mtlan0 -j MARK --set-mark " + policyMark
		rt.MustRun(t, "iptables -t mangle -I "+markRule)
		t.Cleanup(func() { rt.Run("iptables -t mangle -D PREROUTING -i mtlan0 -j MARK --set-mark " + policyMark) })

		if got := askCDN(cdnAddr4); got != answerOf("mtvpn1", cdnAddr4) {
			t.Errorf("included client normal path = %q, want vpn %q", got, answerOf("mtvpn1", cdnAddr4))
		}

		// Simulate the NDM mangle rebuild window: MT_ROUTING jump disappears while NDM's policy mark stays.
		rt.MustRun(t, "iptables -t mangle -D PREROUTING ! -i lo -j MT_ROUTING")
		if got := askCDN(cdnAddr4); !strings.HasPrefix(got, "no answer") {
			t.Errorf("included client leaked during mangle wipe: got %q, want blocked by raw_out", got)
		}

		// After netfilter.d restores MT_ROUTING, VPN routing resumes cleanly.
		if code := api.Status(t, "POST", "/system/hooks/netfilterd", map[string]string{"type": "iptables", "table": "mangle"}); code != 200 {
			t.Fatalf("netfilterd hook = %d, want 200", code)
		}
		WaitFor(t, 5*time.Second, "MT_ROUTING restored", func() bool {
			return containsLine(mtRules(t, "mangle", false), "-A PREROUTING ! -i lo -j MT_ROUTING")
		})
		if got := askCDN(cdnAddr4); got != answerOf("mtvpn1", cdnAddr4) {
			t.Errorf("included client after netfilterd restore = %q, want vpn %q", got, answerOf("mtvpn1", cdnAddr4))
		}

		// Exclude mode: marked (excluded) client must pass direct even during NDM mangle wipe,
		// while unmarked (included) client is routed to VPN and guarded by raw_out during a wipe.
		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled":   true,
			"policy_id": policyID,
			"mode":      "exclude",
		}, nil)
		exclLines := mtRules(t, "raw_out", false)
		if !containsLine(exclLines, "-A MT_ROUTING -m mark --mark "+policyMark+"/0xfffffff -j RETURN") {
			t.Errorf("exclude mode missing policy-mark RETURN in raw_out:\n%s", strings.Join(exclLines, "\n"))
		}

		// Marked client is excluded -> reaches direct path normally and during mangle wipe.
		if got := askCDN(cdnAddr4); got != answerOf("mtdir1", cdnAddr4) {
			t.Errorf("excluded client in exclude mode = %q, want direct %q", got, answerOf("mtdir1", cdnAddr4))
		}
		rt.MustRun(t, "iptables -t mangle -D PREROUTING ! -i lo -j MT_ROUTING")
		if got := askCDN(cdnAddr4); got != answerOf("mtdir1", cdnAddr4) {
			t.Errorf("excluded client blocked during mangle wipe = %q, want direct %q", got, answerOf("mtdir1", cdnAddr4))
		}

		// Remove policy mark -> client is now included in exclude mode -> blocked by raw_out while MT_ROUTING is gone.
		rt.MustRun(t, "iptables -t mangle -D PREROUTING -i mtlan0 -j MARK --set-mark "+policyMark)
		if got := askCDN(cdnAddr4); !strings.HasPrefix(got, "no answer") {
			t.Errorf("included client in exclude mode leaked during mangle wipe: got %q, want blocked by raw_out", got)
		}

		// Restore mangle via netfilter.d -> unmarked client resumes VPN routing.
		if code := api.Status(t, "POST", "/system/hooks/netfilterd", map[string]string{"type": "iptables", "table": "mangle"}); code != 200 {
			t.Fatalf("netfilterd hook (exclude) = %d, want 200", code)
		}
		WaitFor(t, 5*time.Second, "MT_ROUTING restored (exclude)", func() bool {
			return containsLine(mtRules(t, "mangle", false), "-A PREROUTING ! -i lo -j MT_ROUTING")
		})
		if got := askCDN(cdnAddr4); got != answerOf("mtvpn1", cdnAddr4) {
			t.Errorf("included client in exclude mode after restore = %q, want vpn %q", got, answerOf("mtvpn1", cdnAddr4))
		}
	}

	// Graceful shutdown must completely clean up raw_out.
	if err := d.Stop(15 * time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if left := mtRules(t, "raw_out", false); len(left) != 0 {
		t.Errorf("raw_out leftovers after SIGTERM:\n%s", strings.Join(left, "\n"))
	}
}

// Runtime policy deletion degrades safely (fail-closed in include, fail-open in exclude) and recovers when
// recreated; NFQUEUE include mode installs the MT_DNSQ_Q subchain with active route marks; FakeIP + policy
// include keeps reply rules and data-plane routing working.
func TestKeeneticPolicyDegradationNFQueueAndFakeIP(t *testing.T) {
	requireKeenetic(t)

	const policyID = "Policy0"
	createPolicy := func() {
		rt.MustRun(t, "ndmc -c 'ip policy "+policyID+"'")
		rt.Run("ndmc -c 'ip policy " + policyID + " permit global ISP'")
	}
	waitPolicyAvailable := func(want bool) {
		t.Helper()
		WaitFor(t, 15*time.Second, "Keenetic RCI policy available", func() bool {
			c, body, err := api.Do("GET", "/keenetic/policies", nil)
			if err != nil || c != http.StatusOK {
				return false
			}
			var res struct {
				Policies []struct {
					ID        string `json:"id"`
					Available bool   `json:"available"`
				} `json:"policies"`
			}
			if json.Unmarshal(body, &res) != nil {
				return false
			}
			for _, p := range res.Policies {
				if p.ID == policyID {
					return p.Available == want
				}
			}
			return !want
		})
	}

	createPolicy()
	t.Cleanup(func() { rt.Run("ndmc -c 'no ip policy " + policyID + "'") })

	type policyStatus struct {
		Runtime struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"runtime"`
	}

	t.Run("runtime deletion fail-closed include and fail-open exclude", func(t *testing.T) {
		StartDaemon(t, DaemonConfig{ShowAll: true})
		api.CreateGroup(t, Group{Name: "kn-deg", Interface: wan, Enable: ptr(true)})
		waitPolicyAvailable(true)

		var st policyStatus
		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled": true, "policy_id": policyID, "mode": "include",
		}, &st)
		if st.Runtime.State != "ready" {
			t.Fatalf("include status = %+v, want ready", st)
		}

		// Delete policy in NDM and fire netfilter.d hook -> include must fail-closed.
		rt.MustRun(t, "ndmc -c 'no ip policy "+policyID+"'")
		waitPolicyAvailable(false)
		rt.MustRun(t, "type=iptables table=mangle "+keeneticNetfilterHook)
		WaitFor(t, 15*time.Second, "policy unavailable after deletion", func() bool {
			var cur policyStatus
			api.OK(t, "GET", "/keenetic/policy", nil, &cur)
			return cur.Runtime.State == "unavailable" && cur.Runtime.Reason == "POLICY_NOT_FOUND"
		})
		s := snapshot(t)
		if !containsLine(s.mangle4, "-A MT_ROUTING -j RETURN") || !containsLine(s.nat4, "-A MT_DNSOR -j RETURN") {
			t.Errorf("include mode did not fail-closed when policy disappeared:\nmangle4=%v\nnat4=%v", s.mangle4, s.nat4)
		}

		// Exclude mode with absent policy must stay open (no policy RETURN guard).
		st = policyStatus{}
		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled": true, "policy_id": policyID, "mode": "exclude",
		}, &st)
		if st.Runtime.State != "unavailable" || st.Runtime.Reason != "POLICY_NOT_FOUND" {
			t.Fatalf("exclude absent status = %+v", st)
		}
		s = snapshot(t)
		if containsLine(s.mangle4, "-A MT_ROUTING -j RETURN") || containsLine(s.mangle4, "/0xfffffff -j RETURN") {
			t.Errorf("exclude mode should stay open when policy is absent:\nmangle4=%v", s.mangle4)
		}

		// Recreate policy -> recovers automatically to ready after netfilter.d sync.
		createPolicy()
		waitPolicyAvailable(true)
		rt.MustRun(t, "type=iptables table=mangle "+keeneticNetfilterHook)
		WaitFor(t, 15*time.Second, "policy recovered", func() bool {
			var cur policyStatus
			api.OK(t, "GET", "/keenetic/policy", nil, &cur)
			return cur.Runtime.State == "ready" && cur.Runtime.Reason == ""
		})
		s = snapshot(t)
		if !containsLine(s.mangle4, "-A MT_ROUTING -m mark --mark ") {
			t.Errorf("exclude mark guard not restored after recovery:\n%s", strings.Join(s.mangle4, "\n"))
		}
	})

	t.Run("nfqueue include subchain with route marks", func(t *testing.T) {
		requireNFQueue(t)
		createPolicy()
		StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
		api.CreateGroup(t, Group{Name: "kn-nfq", Interface: wan, Enable: ptr(true)})
		waitPolicyAvailable(true)

		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled": true, "policy_id": policyID, "mode": "include",
		}, nil)
		WaitFor(t, 10*time.Second, "MT_DNSQ_Q subchain", func() bool {
			m := mtRules(t, "mangle", false)
			return containsLine(m, "-A MT_DNSQ -m connmark --mark ") &&
				containsLine(m, "-g MT_DNSQ_Q") &&
				containsLine(m, "-A MT_DNSQ_Q ")
		})

		// Disabling policy collapses MT_DNSQ_Q subchain cleanly.
		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled": false, "policy_id": policyID, "mode": "include",
		}, nil)
		WaitFor(t, 10*time.Second, "MT_DNSQ_Q removed", func() bool {
			return !containsLine(mtRules(t, "mangle", false), "MT_DNSQ_Q")
		})
	})

	t.Run("fakeip with policy include", func(t *testing.T) {
		requireVeth(t)
		createPolicy()
		fakeIPNetwork(t)
		SetZone(t,
			ZoneRecord{Name: "fake-kn.test", Type: "A", Value: cdnAddr4},
			ZoneRecord{Name: "unmarked-kn.test", Type: "A", Value: cdnAddr4},
		)
		d := StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
		vpnGroup(t, "kn-fake", "domain", "fake-kn.test")
		waitPolicyAvailable(true)

		api.OK(t, "PUT", "/keenetic/policy", map[string]any{
			"enabled": true, "policy_id": policyID, "mode": "include",
		}, nil)

		// Verify FakeIP reply rule exists alongside policy mark guards.
		if s := snapshot(t); !strings.Contains(s.rules4, "iif mtvpn0") {
			t.Errorf("FakeIP reply ip rule missing under Keenetic policy:\n%s", s.rules4)
		}

		// Extract policy mark from mangle MT_ROUTING.
		markRe := regexp.MustCompile(`--mark (0x[0-9a-fA-F]+)/0xfffffff -j RETURN`)
		var policyMark string
		for _, l := range mtRules(t, "mangle", false) {
			if m := markRe.FindStringSubmatch(l); m != nil {
				policyMark = m[1]
				break
			}
		}
		if policyMark == "" {
			t.Fatalf("policy mark not found in mangle MT_ROUTING:\n%s", strings.Join(mtRules(t, "mangle", false), "\n"))
		}

		// Unmarked LAN DNS query must bypass MT_DNSOR in include mode.
		_, _ = exchange("udp", "unmarked-kn.test", "A")
		time.Sleep(500 * time.Millisecond)
		if d.CountLog(`requested record.*unmarked-kn\.test`) != 0 {
			t.Errorf("unmarked LAN DNS query was intercepted by MT_DNSOR in include mode")
		}

		// Mark LAN DNS queries (br0:53) and mtlan0 data packets with policyMark (simulating NDM policy marking).
		dnsMarkRule := "-i " + lanIface + " -p udp --dport 53 -j MARK --set-mark " + policyMark
		dataMarkRule := "-i mtlan0 -j MARK --set-mark " + policyMark
		rt.MustRun(t, "iptables -t mangle -I PREROUTING 1 "+dnsMarkRule+" && iptables -t mangle -I PREROUTING 1 "+dataMarkRule)
		t.Cleanup(func() {
			rt.Run("iptables -t mangle -D PREROUTING " + dnsMarkRule + "; iptables -t mangle -D PREROUTING " + dataMarkRule)
		})

		// Policy-marked DNS query crosses mangle MT_ROUTING (local-addr guard keeps mark) into nat MT_DNSOR -> FakeIP.
		fakeAddr := one(t, "fake-kn.test", "A")
		if !isFake(fakeAddr) {
			t.Fatalf("expected fake IP for policy-marked DNS query, got %s", fakeAddr)
		}
		expectPath(t, "FakeIP included client under Keenetic policy", fakeAddr, "mtvpn1")
	})
}
