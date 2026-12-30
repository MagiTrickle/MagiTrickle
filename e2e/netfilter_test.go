package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	firstMark  = 0x4d616769 // startMarkTableIndex 1298229097
	firstTable = 1298229097
)

var (
	baseRules4       map[string]bool
	baseRules6       map[string]bool
	maskedFwmarkLine = regexp.MustCompile(`fwmark\s+0x[0-9a-fA-F]+/`)
)

func captureBaseIPRules() {
	baseRules4 = parseRuleLines(rawIPRules(false))
	if ipv6Supported {
		baseRules6 = parseRuleLines(rawIPRules(true))
	}
}

func rawIPRules(v6 bool) string {
	cmd := "ip rule | grep -E 'fwmark .* (lookup [0-9]+|iif )' || true"
	if v6 {
		cmd = "ip -6 rule | grep -E 'fwmark .* (lookup [0-9]+|iif )' || true"
	}
	out, _ := rt.Run(cmd)
	return out
}

func parseRuleLines(out string) map[string]bool {
	set := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			set[line] = true
		}
	}
	return set
}

// mtIPRules returns fwmark ip-rule lines added on top of the firmware's own rules (skipping baseline and
// masked Keenetic policy rules like "fwmark 0xffffd00/0xfffff00 lookup ...").
func mtIPRules(t testing.TB, v6 bool) string {
	t.Helper()
	if v6 && !ipv6Supported {
		return ""
	}
	return filterMTIPRules(rawIPRules(v6), v6)
}

func filterMTIPRules(raw string, v6 bool) string {
	base := baseRules4
	if v6 {
		base = baseRules6
	}
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || base[line] || maskedFwmarkLine.MatchString(line) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// mtState snapshots everything MagiTrickle leaves in the kernel.
type mtState struct {
	filter4, mangle4, nat4 []string
	filter6, mangle6, nat6 []string
	sets                   []string
	rules4, rules6         string
}

func snapshot(t testing.TB) mtState {
	t.Helper()
	cmd := "set -e; printf '===SETS===\\n'; ipset list -n | grep '^mt_' || true; " +
		"printf '===V4===\\n'; iptables-save; " +
		"printf '===R4===\\n'; ip rule | grep -E 'fwmark .* (lookup [0-9]+|iif )' || true"
	if ipv6Supported {
		cmd += "; printf '===V6===\\n'; ip6tables-save; " +
			"printf '===R6===\\n'; ip -6 rule | grep -E 'fwmark .* (lookup [0-9]+|iif )' || true"
	}
	out := rt.MustRun(t, cmd)

	var s mtState
	var r4, r6 strings.Builder
	section, table := "", ""
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case "===SETS===", "===V4===", "===R4===", "===V6===", "===R6===":
			section, table = strings.TrimSpace(line), ""
			continue
		}
		switch section {
		case "===SETS===":
			if f := strings.TrimSpace(line); f != "" {
				s.sets = append(s.sets, f)
			}
		case "===V4===":
			if strings.HasPrefix(line, "*") {
				table = strings.TrimSpace(line[1:])
			} else if strings.Contains(line, "MT_") {
				switch table {
				case "filter":
					s.filter4 = append(s.filter4, line)
				case "mangle":
					s.mangle4 = append(s.mangle4, line)
				case "nat":
					s.nat4 = append(s.nat4, line)
				}
			}
		case "===R4===":
			r4.WriteString(line)
			r4.WriteByte('\n')
		case "===V6===":
			if strings.HasPrefix(line, "*") {
				table = strings.TrimSpace(line[1:])
			} else if strings.Contains(line, "MT_") {
				switch table {
				case "filter":
					s.filter6 = append(s.filter6, line)
				case "mangle":
					s.mangle6 = append(s.mangle6, line)
				case "nat":
					s.nat6 = append(s.nat6, line)
				}
			}
		case "===R6===":
			r6.WriteString(line)
			r6.WriteByte('\n')
		}
	}
	s.rules4 = filterMTIPRules(r4.String(), false)
	if ipv6Supported {
		s.rules6 = filterMTIPRules(r6.String(), true)
	}
	return s
}

func (s mtState) empty() bool {
	return len(s.filter4)+len(s.mangle4)+len(s.nat4)+len(s.filter6)+len(s.mangle6)+len(s.nat6)+len(s.sets) == 0 &&
		strings.TrimSpace(s.rules4+s.rules6) == ""
}

func (s mtState) String() string {
	return fmt.Sprintf("filter4=%v\nmangle4=%v\nnat4=%v\nfilter6=%v\nmangle6=%v\nnat6=%v\nsets=%v\nrules4=%q rules6=%q",
		s.filter4, s.mangle4, s.nat4, s.filter6, s.mangle6, s.nat6, s.sets, s.rules4, s.rules6)
}

func count(lines []string, sub string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// jumps counts `-A <parent> ... -j <chain>` rules.
func jumps(lines []string, parent, chain string) int {
	prefix := "-A " + parent + " "
	suffix := " -j " + chain
	n := 0
	for _, l := range lines {
		s := strings.TrimSpace(l)
		if strings.HasPrefix(s, prefix) && strings.HasSuffix(s, suffix) {
			n++
		}
	}
	return n
}

func TestNetfilterLayout(t *testing.T) {
	newVPN(t, "nwg5")
	UseDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "layout", Interface: "nwg5", Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "chains", func() bool { return count(mtRules(t, "mangle", false), g.ID) > 0 })
	s := snapshot(t)
	chain := routeChain(g.ID)
	set4, set6 := ipsetName(g.ID, false), ipsetName(g.ID, true)

	checks := []struct {
		name  string
		lines []string
		want  []string
	}{
		{"filter4", s.filter4, []string{
			"-A FORWARD -j MT_ROUTING",
			"-A MT_ROUTING -j " + chain,
			fmt.Sprintf("-A %s -o nwg5 -m set --match-set %s dst -j ACCEPT", chain, set4)}},
		{"mangle4", s.mangle4, []string{
			"-A PREROUTING ! -i lo -j MT_ROUTING",
			"-A MT_ROUTING -j " + chain,
			"-A " + chain + " -m conntrack --ctdir REPLY -j RETURN",
			fmt.Sprintf("-A %s -m set --match-set %s dst -j MARK --set-xmark 0x%x/0xffffffff", chain, set4, firstMark),
			fmt.Sprintf("-A %s -m set --match-set %s dst -j CONNMARK --save-mark", chain, set4)}},
		{"nat4", s.nat4, []string{
			"-A POSTROUTING -j MT_ROUTING",
			"-A MT_ROUTING -j " + chain,
			fmt.Sprintf("-A %s -m set --match-set %s dst -j MASQUERADE", chain, set4)}},
	}
	if ipv6Supported {
		checks = append(checks,
			struct {
				name  string
				lines []string
				want  []string
			}{"filter6", s.filter6, []string{
				fmt.Sprintf("-A %s -o nwg5 -m set --match-set %s dst -j ACCEPT", chain, set6)}},
			struct {
				name  string
				lines []string
				want  []string
			}{"mangle6", s.mangle6, []string{
				fmt.Sprintf("-A %s -m set --match-set %s dst -j MARK --set-xmark 0x%x/0xffffffff", chain, set6, firstMark)}},
			struct {
				name  string
				lines []string
				want  []string
			}{"nat6", s.nat6, []string{
				fmt.Sprintf("-A %s -m set --match-set %s dst -j MASQUERADE", chain, set6)}},
		)
	}
	for _, tc := range checks {
		for _, w := range tc.want {
			if !containsLine(tc.lines, w) {
				t.Errorf("%s: missing %q in\n%s", tc.name, w, strings.Join(tc.lines, "\n"))
			}
		}
	}
	wantSets := 1
	if ipv6Supported {
		wantSets = 2
	}
	if len(s.sets) != wantSets {
		t.Errorf("ipsets = %v, want %d sets", s.sets, wantSets)
	}
	if !strings.Contains(s.rules4, fmt.Sprintf("fwmark 0x%x lookup %d", firstMark, firstTable)) {
		t.Errorf("ip rule: %q", s.rules4)
	}
	if ipv6Supported && !strings.Contains(s.rules6, fmt.Sprintf("fwmark 0x%x lookup %d", firstMark, firstTable)) {
		t.Errorf("ip -6 rule: %q", s.rules6)
	}
	// Every jump is installed exactly once.
	jumpChecks := map[string]struct {
		lines  []string
		parent string
	}{"filter4": {s.filter4, "FORWARD"}, "mangle4": {s.mangle4, "PREROUTING"}, "nat4": {s.nat4, "POSTROUTING"}}
	if ipv6Supported {
		jumpChecks["filter6"] = struct {
			lines  []string
			parent string
		}{s.filter6, "FORWARD"}
		jumpChecks["mangle6"] = struct {
			lines  []string
			parent string
		}{s.mangle6, "PREROUTING"}
		jumpChecks["nat6"] = struct {
			lines  []string
			parent string
		}{s.nat6, "POSTROUTING"}
	}
	for name, j := range jumpChecks {
		if n := jumps(j.lines, j.parent, "MT_ROUTING"); n != 1 {
			t.Errorf("%s: %d jumps to MT_ROUTING, want 1", name, n)
		}
		if n := jumps(j.lines, "MT_ROUTING", chain); n != 1 {
			t.Errorf("%s: %d jumps to %s, want 1", name, n, chain)
		}
	}
}

func TestDNSRemapRules(t *testing.T) {
	UseDaemon(t, DaemonConfig{})
	var s mtState
	WaitFor(t, 5*time.Second, "DNSOR", func() bool { s = snapshot(t); return count(s.nat4, "MT_DNSOR") > 0 })

	for _, proto := range []string{"tcp", "udp"} {
		want := fmt.Sprintf("-A MT_DNSOR -d 192.168.1.1/32 -p %s -m %s --dport 53 -j DNAT --to-destination :3553", proto, proto)
		if !containsLine(s.nat4, want) {
			t.Errorf("missing %q in\n%s", want, strings.Join(s.nat4, "\n"))
		}
	}
	// The redirect must be the first rule of nat PREROUTING so other DNS redirects cannot pre-empt it.
	first := rt.MustRun(t, "iptables -t nat -S PREROUTING | sed -n 2p")
	if strings.TrimSpace(first) != "-A PREROUTING -j MT_DNSOR" {
		t.Errorf("first PREROUTING rule: %q", first)
	}
	if ipv6Supported {
		if !containsLine(s.nat6, "-A PREROUTING -j MT_DNSOR") {
			t.Errorf("IPv6 remap jump missing:\n%s", strings.Join(s.nat6, "\n"))
		}
		if out, err := rt.Run("ip -6 addr show dev " + lanIface); err == nil && strings.Contains(out, "inet6 ") {
			if !containsLine(s.nat6, "--dport 53 -j DNAT --to-destination :3553") {
				t.Errorf("IPv6 remap missing:\n%s", strings.Join(s.nat6, "\n"))
			}
		}
	}
	// Only the LAN-facing address of the router is redirected, not arbitrary DNS traffic.
	if containsLine(s.nat4, "-d 0.0.0.0/0") {
		t.Errorf("DNSOR matches every destination")
	}
}

func TestDisableRemap53(t *testing.T) {
	StartDaemon(t, DaemonConfig{DisableRemap53: true})
	api.CreateGroup(t, Group{Name: "g", Interface: wan, Enable: ptr(true)})
	time.Sleep(time.Second)
	s := snapshot(t)
	if count(s.nat4, "MT_DNSOR")+count(s.nat6, "MT_DNSOR") != 0 {
		t.Errorf("DNSOR present with disableRemap53:\n%s", s)
	}
}

func TestDisableIPv6(t *testing.T) {
	StartDaemon(t, DaemonConfig{DisableIPv6: true})
	g := api.CreateGroup(t, Group{Name: "g", Interface: wan, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "v4 chains", func() bool { return count(mtRules(t, "mangle", false), g.ID) > 0 })
	s := snapshot(t)
	if len(s.filter6)+len(s.mangle6)+len(s.nat6) != 0 {
		t.Errorf("ip6tables rules with disableIPv6:\n%s", s)
	}
	if strings.Contains(s.rules6, "fwmark") {
		t.Errorf("IPv6 ip rule with disableIPv6: %q", s.rules6)
	}
	for _, set := range s.sets {
		if strings.HasSuffix(set, "_6") {
			t.Errorf("IPv6 ipset %s created with disableIPv6", set)
		}
	}
}

func TestDisableIPv4(t *testing.T) {
	requireIPv6(t)
	StartDaemon(t, DaemonConfig{DisableIPv4: true})
	g := api.CreateGroup(t, Group{Name: "g", Interface: wan, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "v6 chains", func() bool { return count(mtRules(t, "mangle", true), g.ID) > 0 })
	s := snapshot(t)
	if len(s.filter4)+len(s.mangle4)+len(s.nat4) != 0 {
		t.Errorf("iptables rules with disableIPv4:\n%s", s)
	}
	for _, set := range s.sets {
		if strings.HasSuffix(set, "_4") {
			t.Errorf("IPv4 ipset %s created with disableIPv4", set)
		}
	}
}

func TestGroupDisableEnableDelete(t *testing.T) {
	UseDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "toggle", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "subnet", Rule: "192.0.2.10", Enable: true}}})
	waitMembers(t, ipsetName(g.ID, false), "192.0.2.10")

	gone := func() bool {
		s := snapshot(t)
		return count(s.mangle4, g.ID)+count(s.filter4, g.ID)+count(s.nat4, g.ID)+
			count(s.mangle6, g.ID)+count(s.filter6, g.ID)+count(s.nat6, g.ID) == 0 &&
			!strings.Contains(strings.Join(s.sets, " "), g.ID) && !strings.Contains(s.rules4, "fwmark")
	}
	present := func() bool {
		s := snapshot(t)
		if ipv6Supported {
			return count(s.mangle4, g.ID) > 0 && count(s.nat6, g.ID) > 0 && len(s.sets) == 2
		}
		return count(s.mangle4, g.ID) > 0 && len(s.sets) == 1
	}

	// Disable through PUT.
	g.Enable = ptr(false)
	api.OK(t, "PUT", "/groups/"+g.ID, g, nil)
	WaitFor(t, 5*time.Second, "group torn down", gone)

	// And back on: sets are repopulated from the rules.
	g.Enable = ptr(true)
	api.OK(t, "PUT", "/groups/"+g.ID, g, nil)
	WaitFor(t, 5*time.Second, "group set up again", present)
	waitMembers(t, ipsetName(g.ID, false), "192.0.2.10")

	// Changing the interface re-creates the filter rule for the new device.
	g.Interface = lanIface
	api.OK(t, "PUT", "/groups/"+g.ID, g, nil)
	WaitFor(t, 5*time.Second, "interface change", func() bool { return count(mtRules(t, "filter", false), "-o "+lanIface) == 1 })
	if s := snapshot(t); count(s.filter4, "-o "+wan) != 0 {
		t.Errorf("old interface still in filter chain: %v", s.filter4)
	}

	api.OK(t, "DELETE", "/groups/"+g.ID, nil, nil)
	WaitFor(t, 5*time.Second, "group deleted", gone)
}

func TestMultipleGroupsGetDistinctMarks(t *testing.T) {
	UseDaemon(t, DaemonConfig{})
	g1 := api.CreateGroup(t, Group{Name: "one", Interface: wan, Enable: ptr(true)})
	g2 := api.CreateGroup(t, Group{Name: "two", Interface: lanIface, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "both groups", func() bool {
		s := snapshot(t)
		return count(s.mangle4, g1.ID) > 0 && count(s.mangle4, g2.ID) > 0
	})
	s := snapshot(t)
	marks := map[string]string{}
	for _, l := range s.mangle4 {
		for _, g := range []Group{g1, g2} {
			if strings.Contains(l, "-A "+routeChain(g.ID)+" ") && strings.Contains(l, "--set-xmark") {
				marks[g.ID] = l[strings.Index(l, "--set-xmark"):]
			}
		}
	}
	if len(marks) != 2 || marks[g1.ID] == marks[g2.ID] {
		t.Errorf("marks are not distinct: %v", marks)
	}
	if n := strings.Count(s.rules4, "fwmark"); n != 2 {
		t.Errorf("ip rules = %q, want 2 fwmark rules", s.rules4)
	}
}

// SIGTERM must remove every trace of the daemon from the router.
func TestGracefulShutdownCleansUp(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "clean", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "subnet", Rule: "192.0.2.11", Enable: true}}})
	WaitFor(t, 5*time.Second, "chains", func() bool { return count(mtRules(t, "mangle", false), g.ID) > 0 })

	if err := d.Stop(15 * time.Second); err != nil {
		t.Fatal(err)
	}
	d.WaitLog("service stopped", time.Second)
	s := snapshot(t)
	if !s.empty() {
		t.Errorf("leftovers after SIGTERM:\n%s", s)
	}
	for _, f := range []string{pidFile, sockFile} {
		if _, err := rt.Run("test -e " + f); err == nil {
			t.Errorf("%s left after SIGTERM", f)
		}
	}
}

// After SIGKILL the next start must not duplicate or leak rules.
func TestStartupCleansStaleState(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "stale", Interface: wan, Enable: ptr(true)})
	api.Save(t)
	WaitFor(t, 5*time.Second, "chains", func() bool { return count(mtRules(t, "mangle", false), g.ID) > 0 })

	d.Signal("KILL")
	WaitFor(t, 5*time.Second, "daemon killed", d.Exited)
	if s := snapshot(t); s.empty() {
		t.Fatal("SIGKILL cleaned up, so the test proves nothing")
	}
	// Keep the stale pidFile and sockFile left by SIGKILL: startup must take over cleanly.
	spawnDaemon(t)
	WaitFor(t, 5*time.Second, "chains again", func() bool { return count(mtRules(t, "mangle", false), g.ID) > 0 })
	time.Sleep(time.Second)
	s := snapshot(t)
	for name, j := range map[string]struct {
		lines  []string
		parent string
	}{"mangle4": {s.mangle4, "PREROUTING"}, "filter4": {s.filter4, "FORWARD"}, "nat4": {s.nat4, "POSTROUTING"}} {
		if n := jumps(j.lines, j.parent, "MT_ROUTING"); n != 1 {
			t.Errorf("%s: %d jumps to MT_ROUTING after restart:\n%s", name, n, strings.Join(j.lines, "\n"))
		}
		if n := jumps(j.lines, "MT_ROUTING", routeChain(g.ID)); n != 1 {
			t.Errorf("%s: %d jumps to the route of %s after restart:\n%s", name, n, g.ID, strings.Join(j.lines, "\n"))
		}
	}
	wantSets := 1
	if ipv6Supported {
		wantSets = 2
	}
	if len(s.sets) != wantSets {
		t.Errorf("ipsets after restart: %v", s.sets)
	}
	if n := strings.Count(s.rules4, "fwmark"); n != 1 || !strings.Contains(s.rules4, fmt.Sprintf("0x%x", firstMark)) {
		t.Errorf("ip rules after restart: %q (stale rule not removed, or mark moved)", s.rules4)
	}
	if out := rt.MustRun(t, "ip route show table all | grep -c 'table 1298229098' || true"); strings.TrimSpace(out) != "0" {
		t.Errorf("stale routing table left behind: %s", out)
	}
	if n := count(s.nat4, "-A PREROUTING -j MT_DNSOR"); n != 1 {
		t.Errorf("DNSOR jumps = %d", n)
	}
}

// Marks are allocated as the first free index, so a foreign rule between ours leaves a gap and must stay untouched:
// only rules whose table holds our blackhole route are removed on start.
func TestStartupLeavesForeignIPRulesAlone(t *testing.T) {
	foreign := firstTable + 1 // sits between the two groups below, so one of ours is allocated after the gap
	rt.MustRun(t, fmt.Sprintf("ip rule add fwmark %d lookup %d && ip route add default dev %s table %d", foreign, foreign, wan, foreign))
	t.Cleanup(func() {
		rt.Run(fmt.Sprintf("ip rule del fwmark %d lookup %d; ip route flush table %d", foreign, foreign, foreign))
	})

	d := StartDaemon(t, DaemonConfig{})
	api.CreateGroup(t, Group{Name: "before-gap", Interface: wan, Enable: ptr(true)})
	api.CreateGroup(t, Group{Name: "after-gap", Interface: wan, Enable: ptr(true)})
	WaitFor(t, 5*time.Second, "both groups routed", func() bool {
		return strings.Contains(routeTable(t, false, firstTable), "blackhole") && strings.Contains(routeTable(t, false, firstTable+2), "blackhole")
	})
	d.Signal("KILL")
	WaitFor(t, 5*time.Second, "daemon killed", d.Exited)

	// The next instance has no groups: everything of ours must go, the foreign rule and its table must stay.
	rt.MustPut(t, configPath, []byte(DaemonConfig{}.YAML()), 0o644)
	spawnDaemon(t)

	WaitFor(t, 5*time.Second, "ours removed", func() bool {
		return routeTable(t, false, firstTable) == "" && routeTable(t, false, firstTable+2) == ""
	})
	rules := mtIPRules(t, false)
	if n := strings.Count(rules, "fwmark"); n != 1 || !strings.Contains(rules, fmt.Sprintf("lookup %d", foreign)) {
		t.Errorf("ip rules after restart: %q, want only the foreign one", rules)
	}
	if table := routeTable(t, false, foreign); !strings.Contains(table, "default dev "+wan) {
		t.Errorf("foreign routing table was flushed: %q", table)
	}
}

func TestIPSetMembersExpire(t *testing.T) {
	StartDaemon(t, DaemonConfig{AdditionalTTL: "1s"})
	g := api.CreateGroup(t, Group{Name: "exp", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "exp.nf.test", Enable: true}}})
	// Keep the member observable throughout waitMembers' six-second window,
	// even when a slow SSH probe runs after the first second.
	SetZone(t, ZoneRecord{Name: "exp.nf.test", Type: "A", Value: "203.0.113.70", TTL: 6})
	query(t, "exp.nf.test", "A")
	waitMembers(t, ipsetName(g.ID, false), "203.0.113.70")
	WaitFor(t, 10*time.Second, "member to expire", func() bool { return len(ipsetMembers(t, ipsetName(g.ID, false))) == 0 })
}

// A restarted daemon must remove iptables entries it no longer owns: leftovers of a killed instance,
// of a group that is gone from the config, and hand-made chains under its prefix.
func TestRestartRemovesStaleIPTablesEntries(t *testing.T) {
	d := StartDaemon(t, DaemonConfig{})
	g := api.CreateGroup(t, Group{Name: "doomed", Interface: wan, Enable: ptr(true)})
	chain := routeChain(g.ID)
	WaitFor(t, 5*time.Second, "chains", func() bool { return jumps(mtRules(t, "mangle", false), "MT_ROUTING", chain) == 1 })

	// Config on disk has no groups, so after the crash nobody will ever clean "doomed" except the startup sweep.
	d.Signal("KILL")
	WaitFor(t, 5*time.Second, "daemon killed", d.Exited)
	rt.MustRun(t, "rm -f "+pidFile+" "+sockFile)

	// Plus a foreign leftover under the prefix, in every table of supported families.
	tools := []string{"iptables"}
	if ipv6Supported {
		tools = append(tools, "ip6tables")
	}
	for _, tool := range tools {
		for _, table := range []string{"filter", "mangle", "nat"} {
			parent := map[string]string{"filter": "FORWARD", "mangle": "PREROUTING", "nat": "POSTROUTING"}[table]
			rt.MustRun(t, fmt.Sprintf("%[1]s -t %[2]s -N MT_deadbeef && %[1]s -t %[2]s -A MT_deadbeef -j RETURN && %[1]s -t %[2]s -A %[3]s -j MT_deadbeef", tool, table, parent))
		}
	}
	// ...and orphaned sets from deleted groups and legacy subscription naming ("mt_sub-...").
	setSetup := "ipset create mt_deadbeef_4 hash:net && ipset create mt_sub-deadbeef_4 hash:net && ipset create other_keep hash:ip"
	if ipv6Supported {
		setSetup = "ipset create mt_deadbeef_4 hash:net && ipset create mt_deadbeef_6 hash:net family inet6 && ipset create mt_sub-deadbeef_4 hash:net && ipset create mt_sub-deadbeef_6 hash:net family inet6 && ipset create other_keep hash:ip"
	}
	rt.MustRun(t, setSetup)
	t.Cleanup(func() { rt.Run("ipset destroy other_keep") })
	before := snapshot(t)
	for _, c := range []string{chain, "MT_deadbeef"} {
		if count(before.mangle4, c) == 0 || (ipv6Supported && count(before.nat6, c) == 0) {
			t.Fatalf("setup failed, %s not present:\n%s", c, before)
		}
	}

	spawnDaemon(t)
	WaitFor(t, 10*time.Second, "stale entries swept", func() bool {
		s := snapshot(t)
		for _, c := range []string{chain, "MT_deadbeef"} {
			if count(s.filter4, c)+count(s.mangle4, c)+count(s.nat4, c)+count(s.filter6, c)+count(s.mangle6, c)+count(s.nat6, c) != 0 {
				return false
			}
		}
		return true
	})
	WaitFor(t, 10*time.Second, "orphan ipsets destroyed", func() bool {
		return !ipsetExists(t, "mt_deadbeef_4") && !ipsetExists(t, "mt_deadbeef_6") &&
			!ipsetExists(t, "mt_sub-deadbeef_4") && !ipsetExists(t, "mt_sub-deadbeef_6") &&
			!ipsetExists(t, ipsetName(g.ID, false))
	})
	if !ipsetExists(t, "other_keep") {
		t.Error("the sweep destroyed a set that is not ours")
	}
	// Only the daemon's own redirect remains.
	s := snapshot(t)
	if n := jumps(s.nat4, "PREROUTING", "MT_DNSOR"); n != 1 {
		t.Errorf("DNSOR jumps = %d", n)
	}
}

func jumpPresent(t testing.TB, tool, table, parent, chain string) bool {
	t.Helper()
	_, err := rt.Run(fmt.Sprintf("%s -t %s -C %s -j %s", tool, table, parent, chain))
	return err == nil
}

func TestIPSetMaxElem(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		StartDaemon(t, DaemonConfig{ShowAll: true})
		g := api.CreateGroup(t, Group{Name: "maxelem-def", Interface: wan, Enable: ptr(true)})
		WaitFor(t, 5*time.Second, "ipset", func() bool { return ipsetExists(t, ipsetName(g.ID, false)) })
		hdr := rt.MustRun(t, "ipset list -t "+shq(ipsetName(g.ID, false)))
		if !strings.Contains(hdr, "maxelem 131072") {
			t.Errorf("default ipset header = %q, want maxelem 131072", hdr)
		}
	})

	t.Run("configured", func(t *testing.T) {
		cfg := strings.Replace(
			DaemonConfig{ShowAll: true}.YAML(),
			"      tablePrefix: mt_\n",
			"      tablePrefix: mt_\n      maxElem: 2048\n",
			1,
		)
		StartDaemonRaw(t, cfg)
		g := api.CreateGroup(t, Group{Name: "maxelem-cfg", Interface: wan, Enable: ptr(true)})
		WaitFor(t, 5*time.Second, "ipset", func() bool { return ipsetExists(t, ipsetName(g.ID, false)) })
		hdr := rt.MustRun(t, "ipset list -t "+shq(ipsetName(g.ID, false)))
		if !strings.Contains(hdr, "maxelem 2048") {
			t.Errorf("configured ipset header = %q, want maxelem 2048", hdr)
		}
	})
}
