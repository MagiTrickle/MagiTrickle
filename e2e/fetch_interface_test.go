package e2e

import (
	"strings"
	"testing"
	"time"
)

const (
	fetchDev     = "mtfetch0"
	fetchDevPeer = "mtfetch1"
	fetchAddr    = "198.18.0.1"
	fetchNS      = "mtfetchns"
	fetchNSAddr  = "198.18.0.2" // the server's address in the namespace
	fetchPort    = "8098"
)

// listBehindInterface serves /opt/tmp/www from a server that only answers clients bound to fetchDev.
//
// The Keenetic kernel has no network namespaces, so "reachable only through that interface" is modelled with
// SO_BINDTODEVICE on both ends (a bound socket accepts only packets the sender sent through the same device).
// Elsewhere the server lives in a namespace behind a veth, and the router has no route to it: only a socket bound to
// the veth finds the way (a bound lookup falls back to on-link).
func listBehindInterface(t *testing.T) string {
	t.Helper()
	settleNDMAfter(t)
	host := fetchAddr
	var srv *Process
	var err error
	if isKeenetic {
		rt.MustRun(t, "ip link add "+fetchDev+" type veth peer name "+fetchDevPeer+
			" && ip addr add "+fetchAddr+"/32 dev "+fetchDev+
			" && ip link set "+fetchDevPeer+" up && ip link set "+fetchDev+" up")
		t.Cleanup(func() { rt.Run("ip link del " + fetchDev) })
		srv, err = rt.Spawn("helper-http-dev", "/opt/tmp/helper http "+fetchAddr+":"+fetchPort+" /opt/tmp/www "+fetchDev)
	} else {
		host = fetchNSAddr
		rt.Run("ip netns del " + fetchNS)
		rt.MustRun(t, "ip netns add "+fetchNS+
			" && ip link add "+fetchDev+" type veth peer name "+fetchDevPeer+" netns "+fetchNS+
			" && ip addr add "+fetchAddr+"/24 dev "+fetchDev+" noprefixroute && ip link set "+fetchDev+" up"+
			" && ip -n "+fetchNS+" addr add "+fetchNSAddr+"/24 dev "+fetchDevPeer+
			" && ip -n "+fetchNS+" link set "+fetchDevPeer+" up && ip -n "+fetchNS+" link set lo up")
		t.Cleanup(func() { rt.Run("ip link del " + fetchDev + "; ip netns del " + fetchNS) })
		srv, err = rt.Spawn("helper-http-dev", "ip netns exec "+fetchNS+" /opt/tmp/helper http "+fetchNSAddr+":"+fetchPort+" /opt/tmp/www")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop(5 * time.Second) })

	base := "http://" + host + ":" + fetchPort + "/"
	// The model itself: refused directly, served through the interface.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if out, err := rt.Run("curl -sf -m 3 --interface " + fetchDev + " -o /dev/null " + base); err == nil {
			break
		} else if srv.Exited() || time.Now().After(deadline) {
			t.Fatalf("list server is not reachable through %s: %v %s\n%s", fetchDev, err, out, srv.Log.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := rt.Run("curl -sf -m 3 -o /dev/null " + base); err == nil {
		t.Fatal("list server is reachable directly: the test would prove nothing")
	}
	return base
}

func TestSubscriptionFetchThroughInterface(t *testing.T) {
	base := listBehindInterface(t)
	StartDaemon(t, DaemonConfig{ShowAll: true})
	rt.MustPut(t, "/opt/tmp/www/behind.txt", []byte("behind.example.org\n198.51.100.0/24\n"), 0o644)
	url := base + "behind.txt"

	// Preview of a new subscription.
	if c := api.Status(t, "GET", "/subscriptions/rules?url="+url, nil); c != 502 {
		t.Errorf("preview directly = %d, want 502", c)
	}
	var preview struct{ Rules []SubRule }
	api.OK(t, "GET", "/subscriptions/rules?url="+url+"&fetchInterface="+fetchDev, nil, &preview)
	if len(preview.Rules) != 2 {
		t.Errorf("preview through %s: %+v", fetchDev, preview.Rules)
	}

	// Manual sync uses the stored interface; the rules get routed as usual.
	var sub Subscription
	api.OK(t, "POST", "/subscriptions?save=true", Subscription{
		Name: "behind", Interface: wan, FetchInterface: fetchDev, Enable: ptr(true), URL: url,
		Interval: ptr(uint32(3600)), LastUpdate: ptr(uint32(0)),
	}, &sub)
	sub = api.Subscriptions(t)[0]
	if sub.FetchInterface != fetchDev {
		t.Fatalf("created: %+v", sub)
	}
	var synced struct{ Rules []SubRule }
	api.OK(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil, &synced)
	if len(synced.Rules) != 2 {
		t.Fatalf("sync through %s: %+v", fetchDev, synced.Rules)
	}
	waitMembers(t, subSet(sub.ID, false), "198.51.100.0/24")
	if cfg := rt.MustRun(t, "cat "+configPath); !strings.Contains(cfg, "fetch_interface: "+fetchDev) {
		t.Errorf("fetch_interface not saved:\n%s", cfg)
	}

	// An override applies to this sync only.
	if c := api.Status(t, "POST", "/subscriptions/"+sub.ID+"/sync", map[string]string{"fetchInterface": ""}); c != 502 {
		t.Errorf("sync with a direct override = %d, want 502", c)
	}
	if c := api.Status(t, "POST", "/subscriptions/"+sub.ID+"/sync", map[string]string{"fetchInterface": "mtnosuch0"}); c != 502 {
		t.Errorf("sync through a missing interface = %d, want 502", c)
	}
	if got := api.Subscriptions(t)[0]; got.FetchInterface != fetchDev || got.Rules == nil || len(*got.Rules) != 2 {
		t.Errorf("failed override syncs changed the subscription: %+v", got)
	}

	// Switched to direct download, the subscription can't be fetched any more.
	sub = api.Subscriptions(t)[0]
	sub.FetchInterface = ""
	api.OK(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{sub}}, nil)
	if c := api.Status(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil); c != 502 {
		t.Errorf("direct sync = %d, want 502", c)
	}
}

// The automatic update (run at start-up for a subscription that is due) downloads through the saved interface too.
func TestSubscriptionAutoUpdateThroughInterface(t *testing.T) {
	base := listBehindInterface(t)
	rt.MustPut(t, "/opt/tmp/www/auto.txt", []byte("auto.example.org\n"), 0o644)
	StartDaemon(t, DaemonConfig{ShowAll: true, Subscriptions: `  - id: a0a0a0a0
    name: auto
    interface: ` + wan + `
    fetch_interface: ` + fetchDev + `
    enable: true
    url: ` + base + `auto.txt
    interval: 3600
    last_update: 0
    rules: []
`})

	deadline := time.Now().Add(20 * time.Second)
	for {
		subs := api.Subscriptions(t)
		if len(subs) == 1 && subs[0].Rules != nil && len(*subs[0].Rules) == 1 && (*subs[0].Rules)[0].Rule == "auto.example.org" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("subscription was not updated through %s: %+v", fetchDev, subs)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
