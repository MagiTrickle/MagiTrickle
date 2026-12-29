package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// DSCP routing: packets marked with a configured DSCP value take the group's tunnel without DNS/ipset matching,
// while unmarked packets and router-local traffic keep their normal paths.

func askCDNWithDSCP(addr string, dscp int) string {
	client := "198.18.1.2"
	if strings.Contains(addr, ":") {
		client = "2001:db8:1::2"
	}
	out, err := rt.Run(fmt.Sprintf("/opt/tmp/helper ask mtlan1 mtlan0 %s %s 15 %d", client, addr, dscp))
	if err != nil {
		return strings.TrimSpace("no answer " + out)
	}
	return strings.TrimSpace(out)
}

func expectDSCPPath(t *testing.T, what, addr string, dscp int, server string) {
	t.Helper()
	if got := askCDNWithDSCP(addr, dscp); got != answerOf(server, addr) {
		t.Errorf("%s (dscp=%d) via %s: got %q, want %q\nmangle:\n%s\nfilter:\n%s\nnat:\n%s",
			what, dscp, addr, got, answerOf(server, addr),
			strings.Join(mtRules(t, "mangle", false), "\n"),
			strings.Join(mtRules(t, "filter", false), "\n"),
			strings.Join(mtRules(t, "nat", false), "\n"))
	}
}

func TestDSCPNetfilterRules(t *testing.T) {
	// Runs on every target (including Keenetic kernels without veth) to verify xt_dscp autoload and iptables-restore.
	newVPN(t, "nwg5")
	StartDaemon(t, DaemonConfig{ShowAll: true})

	g := api.CreateGroup(t, Group{
		Name:      "qos-rules",
		Interface: "nwg5",
		Enable:    ptr(true),
		Rules: &[]Rule{
			{Type: "dscp", Rule: "26", Enable: true},
			{Type: "dscp", Rule: "EF", Enable: true},
			{Type: "dscp", Rule: "0", Enable: true}, // invalid, must be ignored
		},
	})
	WaitFor(t, 5*time.Second, "DSCP mangle rules installed", func() bool {
		m := mtRules(t, "mangle", false)
		return containsLine(m, "--dscp 0x1a") && containsLine(m, "--dscp 0x2e")
	})

	if containsLine(mtRules(t, "mangle", false), "--dscp 0x00") {
		t.Errorf("invalid DSCP 0 produced a mangle rule:\n%s", strings.Join(mtRules(t, "mangle", false), "\n"))
	}
	if !containsLine(mtRules(t, "filter", false), "-o nwg5 -m mark --mark") {
		t.Errorf("filter missing mark-based ACCEPT for DSCP group:\n%s", strings.Join(mtRules(t, "filter", false), "\n"))
	}
	if !containsLine(mtRules(t, "nat", false), "-m mark --mark") {
		t.Errorf("nat missing mark-based MASQUERADE for DSCP group:\n%s", strings.Join(mtRules(t, "nat", false), "\n"))
	}
	if ipv6Supported {
		m6 := mtRules(t, "mangle", true)
		if !containsLine(m6, "--dscp 0x1a") || !containsLine(m6, "--dscp 0x2e") {
			t.Errorf("IPv6 mangle missing DSCP rules:\n%s", strings.Join(m6, "\n"))
		}
	}

	// Updating DSCP rules on an active group must remove the old matchers and install the new ones.
	api.OK(t, "PUT", "/groups/"+g.ID+"/rules", map[string]any{
		"rules": []Rule{{Type: "dscp", Rule: "34", Enable: true}},
	}, nil)
	WaitFor(t, 5*time.Second, "DSCP mangle rules replaced", func() bool {
		m := mtRules(t, "mangle", false)
		return containsLine(m, "--dscp 0x22") && !containsLine(m, "--dscp 0x1a") && !containsLine(m, "--dscp 0x2e")
	})
	if ipv6Supported {
		m6 := mtRules(t, "mangle", true)
		if !containsLine(m6, "--dscp 0x22") || containsLine(m6, "--dscp 0x1a") || containsLine(m6, "--dscp 0x2e") {
			t.Errorf("IPv6 mangle after DSCP replacement:\n%s", strings.Join(m6, "\n"))
		}
	}

	api.OK(t, "PUT", "/groups/"+g.ID+"/rules", map[string]any{"rules": []Rule{}}, nil)
	WaitFor(t, 5*time.Second, "DSCP rules removed", func() bool {
		return !containsLine(mtRules(t, "mangle", false), "--dscp")
	})
}

func TestDSCPRouting(t *testing.T) {
	fakeIPNetwork(t)
	StartDaemon(t, DaemonConfig{ShowAll: true})

	g := api.CreateGroup(t, Group{
		Name:      "qos-vpn",
		Interface: "mtvpn0",
		Enable:    ptr(true),
		Rules: &[]Rule{
			{Type: "dscp", Rule: "26", Enable: true},
			{Type: "dscp", Rule: "EF", Enable: true}, // 46
			{Type: "dscp", Rule: "18", Enable: false},
		},
	})
	WaitFor(t, 5*time.Second, "DSCP mangle rule", func() bool {
		return containsLine(mtRules(t, "mangle", false), "--dscp")
	})

	// Router's own LAN address must be excluded from DSCP marking in MT_ROUTING.
	if !containsLine(mtRules(t, "mangle", false), "-d 198.18.1.1/32 -j RETURN") {
		t.Errorf("mangle MT_ROUTING missing local router guard for mtlan0:\n%s",
			strings.Join(mtRules(t, "mangle", false), "\n"))
	}

	expectDSCPPath(t, "IPv4 numeric DSCP 26", cdnAddr4, 26, "mtvpn1")
	expectDSCPPath(t, "IPv4 named DSCP EF", cdnAddr4, 46, "mtvpn1")
	expectDSCPPath(t, "IPv4 disabled DSCP 18", cdnAddr4, 18, "mtdir1")
	expectDSCPPath(t, "IPv4 unmarked DSCP 0", cdnAddr4, 0, "mtdir1")

	if ipv6Supported {
		expectDSCPPath(t, "IPv6 numeric DSCP 26", cdnAddr6, 26, "mtvpn1")
		expectDSCPPath(t, "IPv6 named DSCP EF", cdnAddr6, 46, "mtvpn1")
		expectDSCPPath(t, "IPv6 unmarked DSCP 0", cdnAddr6, 0, "mtdir1")
	}

	// Updating DSCP rules on the active group switches live traffic to the new mark only.
	api.OK(t, "PUT", "/groups/"+g.ID+"/rules", map[string]any{
		"rules": []Rule{{Type: "dscp", Rule: "18", Enable: true}},
	}, nil)
	WaitFor(t, 5*time.Second, "DSCP rule updated to 18", func() bool {
		m := mtRules(t, "mangle", false)
		return containsLine(m, "--dscp 0x12") && !containsLine(m, "--dscp 0x1a") && !containsLine(m, "--dscp 0x2e")
	})
	expectDSCPPath(t, "IPv4 old DSCP 26 after update", cdnAddr4, 26, "mtdir1")
	expectDSCPPath(t, "IPv4 new DSCP 18 after update", cdnAddr4, 18, "mtvpn1")
	if ipv6Supported {
		expectDSCPPath(t, "IPv6 old DSCP 26 after update", cdnAddr6, 26, "mtdir1")
		expectDSCPPath(t, "IPv6 new DSCP 18 after update", cdnAddr6, 18, "mtvpn1")
	}

	// Removing the DSCP rule returns colored packets to the direct path.
	api.OK(t, "PUT", "/groups/"+g.ID+"/rules", map[string]any{"rules": []Rule{}}, nil)
	WaitFor(t, 5*time.Second, "DSCP rule removed", func() bool {
		return !containsLine(mtRules(t, "mangle", false), "--dscp")
	})
	expectDSCPPath(t, "IPv4 after removing DSCP rule", cdnAddr4, 18, "mtdir1")
}

func TestDSCPPriorityWithSubnet(t *testing.T) {
	fakeIPNetwork(t)
	StartDaemon(t, DaemonConfig{ShowAll: true})

	dscpGroup := api.CreateGroup(t, Group{
		Name:      "dscp-low",
		Interface: "mtvpn0",
		Enable:    ptr(true),
		Priority:  ptr(100),
		Rules:     &[]Rule{{Type: "dscp", Rule: "26", Enable: true}},
	})
	api.CreateGroup(t, Group{
		Name:      "subnet-high-bh",
		Interface: "blackhole",
		Enable:    ptr(true),
		Priority:  ptr(500),
		Rules:     &[]Rule{{Type: "subnet", Rule: cdnAddr4 + "/32", Enable: true}},
	})
	WaitFor(t, 5*time.Second, "both groups active", func() bool {
		return containsLine(mtRules(t, "mangle", false), "--dscp")
	})

	// Higher-priority blackhole subnet overrides lower-priority DSCP group.
	if got := askCDNWithDSCP(cdnAddr4, 26); !strings.HasPrefix(got, "no answer") {
		t.Errorf("DSCP 26 with higher-priority blackhole subnet: got %q, want no answer", got)
	}

	// Raising DSCP group priority above blackhole sends DSCP 26 through VPN while DSCP 0 stays blocked.
	dscpGroup.Priority = ptr(600)
	api.OK(t, "PUT", "/groups/"+dscpGroup.ID, dscpGroup, nil)
	WaitFor(t, 5*time.Second, "DSCP overrides blackhole", func() bool {
		return askCDNWithDSCP(cdnAddr4, 26) == answerOf("mtvpn1", cdnAddr4)
	})
	if got := askCDNWithDSCP(cdnAddr4, 0); !strings.HasPrefix(got, "no answer") {
		t.Errorf("DSCP 0 with blackhole subnet: got %q, want no answer", got)
	}
}
