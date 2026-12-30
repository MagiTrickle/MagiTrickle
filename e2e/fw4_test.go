package e2e

import (
	"strings"
	"testing"
	"time"
)

// TestOpenWrtFirewall4CoexistenceAndReload checks that DNS interception (proxy and NFQUEUE) and packet routing
// with masquerading keep working alongside a live OpenWrt fw4 (nftables) firewall and survive a firewall reload.
func TestOpenWrtFirewall4CoexistenceAndReload(t *testing.T) {
	if _, err := rt.Run("test -x /etc/init.d/firewall && command -v nft >/dev/null 2>&1"); err != nil {
		t.Skip("OpenWrt fw4 / nft not available")
	}

	fakeIPNetwork(t)
	rt.MustRun(t, "cp /etc/config/firewall /opt/tmp/firewall.bak")
	t.Cleanup(func() {
		rt.Run("cp /opt/tmp/firewall.bak /etc/config/firewall; rm -f /opt/tmp/firewall.bak; /etc/init.d/firewall disable; /etc/init.d/firewall stop; true")
	})

	// Put the test veth interfaces into fw4 zones without masquerading so fw4 filters them like a real router
	// while MagiTrickle's own MASQUERADE on mtvpn0 remains distinguishable from the direct mtdir0 path.
	rt.MustRun(t, `uci batch <<'EOF'
set firewall.e2e_lan=zone
set firewall.e2e_lan.name='e2e_lan'
add_list firewall.e2e_lan.device='mtlan0'
set firewall.e2e_lan.input='ACCEPT'
set firewall.e2e_lan.output='ACCEPT'
set firewall.e2e_lan.forward='ACCEPT'
set firewall.e2e_vpn=zone
set firewall.e2e_vpn.name='e2e_vpn'
add_list firewall.e2e_vpn.device='mtvpn0'
set firewall.e2e_vpn.input='ACCEPT'
set firewall.e2e_vpn.output='ACCEPT'
set firewall.e2e_vpn.forward='REJECT'
set firewall.e2e_dir=zone
set firewall.e2e_dir.name='e2e_dir'
add_list firewall.e2e_dir.device='mtdir0'
set firewall.e2e_dir.input='ACCEPT'
set firewall.e2e_dir.output='ACCEPT'
set firewall.e2e_dir.forward='REJECT'
set firewall.e2e_lan_vpn=forwarding
set firewall.e2e_lan_vpn.src='e2e_lan'
set firewall.e2e_lan_vpn.dest='e2e_vpn'
set firewall.e2e_lan_dir=forwarding
set firewall.e2e_lan_dir.src='e2e_lan'
set firewall.e2e_lan_dir.dest='e2e_dir'
commit firewall
EOF
/etc/init.d/firewall enable && /etc/init.d/firewall start`)

	WaitFor(t, 15*time.Second, "fw4 nftables table", func() bool {
		_, err := rt.Run("nft list table inet fw4 >/dev/null 2>&1")
		return err == nil
	})

	modes := []string{"proxy"}
	if nfqueueSupported {
		modes = append(modes, "nfqueue")
	}

	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			if mode == "nfqueue" {
				routerDNSFromZone(t)
			}
			StartDaemon(t, DaemonConfig{Mode: mode, ShowAll: true})
			g := vpnGroup(t, "fw4-"+mode, "namespace", "fw4-"+mode+".test")
			beforeName := "before.fw4-" + mode + ".test"
			afterName := "after.fw4-" + mode + ".test"
			SetZone(t,
				ZoneRecord{Name: beforeName, Type: "A", Value: cdnAddr4},
				ZoneRecord{Name: afterName, Type: "A", Value: "203.0.113.205"},
			)

			if got := one(t, beforeName, "A"); got != cdnAddr4 {
				t.Fatalf("before reload DNS = %s, want %s", got, cdnAddr4)
			}
			waitMembers(t, ipsetName(g.ID, false), cdnAddr4)
			expectPath(t, "before fw4 reload", cdnAddr4, "mtvpn1")

			rt.MustRun(t, "/etc/init.d/firewall reload")
			rt.MustRun(t, "nft list table inet fw4 >/dev/null")

			s := snapshot(t)
			if n := jumps(s.mangle4, "PREROUTING", "MT_ROUTING"); n != 1 {
				t.Errorf("mangle PREROUTING -> MT_ROUTING jumps after fw4 reload = %d, want 1\n%s", n, strings.Join(s.mangle4, "\n"))
			}
			if mode == "proxy" {
				if n := jumps(s.nat4, "PREROUTING", "MT_DNSOR"); n != 1 {
					t.Errorf("nat PREROUTING -> MT_DNSOR jumps after fw4 reload = %d, want 1\n%s", n, strings.Join(s.nat4, "\n"))
				}
			} else {
				if n := jumps(s.mangle4, "POSTROUTING", "MT_DNSQ"); n != 1 {
					t.Errorf("mangle POSTROUTING -> MT_DNSQ jumps after fw4 reload = %d, want 1\n%s", n, strings.Join(s.mangle4, "\n"))
				}
			}

			if got := one(t, afterName, "A"); got != "203.0.113.205" {
				t.Fatalf("after reload DNS = %s, want 203.0.113.205", got)
			}
			waitMembers(t, ipsetName(g.ID, false), cdnAddr4, "203.0.113.205")
			expectPath(t, "after fw4 reload", cdnAddr4, "mtvpn1")
		})
	}

	t.Run("fakeip+dscp", func(t *testing.T) {
		StartDaemon(t, DaemonConfig{Mode: "proxy", ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
		vpnGroup(t, "fw4-fake", "domain", "fw4-fake.test")
		api.CreateGroup(t, Group{
			Name: "fw4-dscp", Interface: "mtvpn0", Enable: ptr(true),
			Rules: &[]Rule{{Type: "dscp", Rule: "26", Enable: true}},
		})
		SetZone(t, ZoneRecord{Name: "fw4-fake.test", Type: "A", Value: cdnAddr4})
		fake := one(t, "fw4-fake.test", "A")
		if !isFake(fake) {
			t.Fatalf("expected fake IP, got %s", fake)
		}
		expectPath(t, "FakeIP before fw4 reload", fake, "mtvpn1")
		expectDSCPPath(t, "DSCP before fw4 reload", cdnAddr4, 26, "mtvpn1")

		rt.MustRun(t, "/etc/init.d/firewall reload")
		rt.MustRun(t, "nft list table inet fw4 >/dev/null")

		if n := fakeJumps(t); n != 2 {
			t.Errorf("MT_FAKEIP jumps after fw4 reload = %d, want 2", n)
		}
		expectPath(t, "FakeIP after fw4 reload", fake, "mtvpn1")
		expectDSCPPath(t, "DSCP after fw4 reload", cdnAddr4, 26, "mtvpn1")
	})
}
