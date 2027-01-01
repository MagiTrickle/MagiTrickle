//go:build entware_kn

package interfaces

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKeeneticRouterSpecificAPIGetIfaceAliasesUsesBatchRCI(t *testing.T) {
	systemNameRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rci/show/interface":
			if err := json.NewEncoder(w).Encode(map[string]keeneticInterfaceMeta{
				"Wireguard0": {Description: "Home VPN"},
				"Wireguard1": {InterfaceName: "Backup VPN"},
				"Empty0":     {},
			}); err != nil {
				t.Fatalf("encode interface list: %v", err)
			}
		case "/rci/":
			systemNameRequests++
			if r.Method != http.MethodPost {
				t.Fatalf("system-name request method = %s, want POST", r.Method)
			}

			var rawReqs []map[string]map[string]map[string]string
			if err := json.NewDecoder(r.Body).Decode(&rawReqs); err != nil {
				t.Fatalf("decode system-name request: %v", err)
			}
			if len(rawReqs) != 2 {
				t.Fatalf("system-name requests count = %d, want 2 (empty-alias interface should be skipped)", len(rawReqs))
			}

			responseByName := map[string]string{
				"Wireguard0": "nwg0",
				"Wireguard1": "nwg1",
			}
			response := make([]map[string]map[string]map[string]string, len(rawReqs))
			for i, req := range rawReqs {
				if _, hasDetails := req["show"]["interface"]["details"]; hasDetails {
					t.Fatalf("unexpected redundant details field in system-name request: %+v", req)
				}
				name := req["show"]["interface"]["name"]
				response[i] = map[string]map[string]map[string]string{
					"show": {
						"interface": {
							"system-name": responseByName[name],
						},
					},
				}
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Fatalf("encode system-name response: %v", err)
			}
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	api := &KeeneticRouterSpecificAPI{
		BaseURL: server.URL,
		Client:  server.Client(),
	}
	aliases, err := api.GetIfaceAliases()
	if err != nil {
		t.Fatalf("GetIfaceAliases returned error: %v", err)
	}

	if systemNameRequests != 1 {
		t.Fatalf("system-name request count = %d, want 1", systemNameRequests)
	}
	if aliases["nwg0"] != "Home VPN" {
		t.Fatalf("aliases[nwg0] = %q, want Home VPN", aliases["nwg0"])
	}
	if aliases["nwg1"] != "Backup VPN" {
		t.Fatalf("aliases[nwg1] = %q, want Backup VPN", aliases["nwg1"])
	}
}

// GigabitEthernet1 and its Port "0" share the system name eth3; the description must win every time.
func TestKeeneticRouterSpecificAPIPrefersDescriptionOverPortLabel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rci/show/interface":
			_ = json.NewEncoder(w).Encode(map[string]keeneticInterfaceMeta{
				"0":                {InterfaceName: "0"},
				"GigabitEthernet1": {Description: "Broadband connection", InterfaceName: "GigabitEthernet1"},
				"1":                {InterfaceName: "1"},
			})
		case "/rci/":
			var requests []keeneticInterfaceSystemNameRequest
			_ = json.NewDecoder(r.Body).Decode(&requests)
			response := make([]map[string]map[string]map[string]string, len(requests))
			for i := range requests {
				response[i] = map[string]map[string]map[string]string{"show": {"interface": {"system-name": "eth3"}}}
			}
			_ = json.NewEncoder(w).Encode(response)
		}
	}))
	defer server.Close()

	api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
	for i := 0; i < 20; i++ { // map iteration order used to make this flaky
		aliases, err := api.GetIfaceAliases()
		if err != nil {
			t.Fatal(err)
		}
		if aliases["eth3"] != "Broadband connection" {
			t.Fatalf("eth3 alias = %q", aliases["eth3"])
		}
	}
}

func TestKeeneticRouterSpecificAPIGetPolicies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rci/show/ip/policy" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"Policy1": {"description": "  Gaming  ", "mark": "0xFFFFD01"},
			"Policy0": {"description": "VPN", "mark": "ffffd00"},
			"Policy2": {"mark": 0},
			"Policy3": {"description": "Unready"},
			"Policy4": {"description": "", "mark": null},
			"Policy5": {"description": "Legacy32", "mark": "fffffd00"},
			"Policy6": {"description": "LegacyInt32", "mark": 4294966529}
		}`))
	}))
	defer server.Close()

	api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
	policies, err := api.GetPolicies(context.Background())
	if err != nil {
		t.Fatalf("GetPolicies returned error: %v", err)
	}
	if len(policies) != 7 {
		t.Fatalf("len(policies) = %d, want 7", len(policies))
	}

	want := []struct {
		id, name  string
		mark      uint32
		available bool
	}{
		{"Policy0", "VPN", 0xffffd00, true},
		{"Policy1", "Gaming", 0xffffd01, true},
		{"Policy2", "Policy2", 0, true},
		{"Policy3", "Unready", 0, false},
		{"Policy4", "Policy4", 0, false},
		{"Policy5", "Legacy32", 0x0ffffd00, true},
		{"Policy6", "LegacyInt32", 0x0ffffd01, true},
	}
	for i, w := range want {
		got := policies[i]
		if got.ID != w.id || got.Name != w.name || got.Mark != w.mark || got.Available != w.available {
			t.Errorf("policies[%d] = %+v, want %+v", i, got, w)
		}
	}
}

func TestParseKeeneticPoliciesEdgeCases(t *testing.T) {
	if list, err := ParseKeeneticPolicies([]byte(`{}`)); err != nil || len(list) != 0 {
		t.Fatalf("empty object: list=%v, err=%v", list, err)
	}

	invalid := map[string]string{
		"empty":             ``,
		"array":             `[]`,
		"rci status error":  `{"status":[{"status":"error"}]}`,
		"empty policy bits": `{"Policy0":{"mark":"10000000"}}`,
		"mark over 32 bits": `{"Policy0":{"mark":"100000000"}}`,
		"int over 32 bits":  `{"Policy0":{"mark":4294967296}}`,
		"negative mark":     `{"Policy0":{"mark":-1}}`,
		"float mark":        `{"Policy0":{"mark":1.5}}`,
		"bad hex":           `{"Policy0":{"mark":"xyz"}}`,
		"non-object entry":  `{"Policy0":"bad"}`,
		"control char id":   "{\"Policy\x01\":{\"mark\":\"1\"}}",
		"bad description":   `{"Policy0":{"description":123}}`,
	}
	for name, body := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseKeeneticPolicies([]byte(body)); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}

	// Over policy count limit.
	var sb strings.Builder
	sb.WriteByte('{')
	for i := 0; i < keeneticPolicyListLimit+1; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `"Policy%d":{"mark":"1"}`, i)
	}
	sb.WriteByte('}')
	if _, err := ParseKeeneticPolicies([]byte(sb.String())); err == nil {
		t.Fatal("expected error for too many policies")
	}

	// Large route4 payload (>1 MiB) is skipped while streaming without hitting old 1 MiB limit.
	var bigRoutes strings.Builder
	bigRoutes.WriteString(`{"Policy0":{"description":"VPN","mark":"ffffd00","route4":[`)
	for i := 0; i < 20000; i++ {
		if i > 0 {
			bigRoutes.WriteByte(',')
		}
		bigRoutes.WriteString(`{"destination":"198.51.100.0/24","gateway":"10.0.0.1","interface":"Wireguard0"}`)
	}
	bigRoutes.WriteString(`],"route6":[]}}`)
	if bigRoutes.Len() <= 1<<20 {
		t.Fatalf("expected test fixture > 1 MiB, got %d bytes", bigRoutes.Len())
	}
	got, err := ParseKeeneticPolicies([]byte(bigRoutes.String()))
	if err != nil || len(got) != 1 || got[0].ID != "Policy0" || got[0].Name != "VPN" || got[0].Mark != 0xffffd00 || !got[0].Available {
		t.Fatalf("large route4 parse = (%+v, %v)", got, err)
	}
}

func TestKeeneticRouterSpecificAPIGetPoliciesHTTPErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
			defer server.Close()
			api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
			if _, err := api.GetPolicies(context.Background()); err == nil {
				t.Fatalf("expected error for HTTP %d", code)
			}
		})
	}
}

func TestKeeneticRouterSpecificAPIGetClientsUsesDeviceListDetailsNone(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Method != http.MethodPost || r.URL.Path != "/rci/" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Show struct {
				DeviceList struct {
					Details string `json:"details"`
				} `json:"device-list"`
			} `json:"show"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if body.Show.DeviceList.Details != "none" {
			t.Fatalf("details = %q, want none", body.Show.DeviceList.Details)
		}
		_, _ = w.Write([]byte(`{
			"show": {
				"device-list": {
					"host": [
						{"ip": "192.168.10.37", "ip6": ["2001:db8:0:0::1", {"address": "fe80::1%br0"}], "hostname": "vaultwarden", "name": "Vaultwarden", "registered": true, "active": true},
						{"ip": "192.168.10.37", "hostname": "stale-host", "name": "Stale", "registered": true, "active": false},
						{"ip": "192.168.10.38", "hostname": "laptop", "name": "", "registered": false, "active": true},
						{"ip": "::ffff:192.168.10.39", "name": "  Mapped  ", "active": true},
						{"ip": "0.0.0.0", "name": "Unspecified", "active": true},
						{"ip": "192.168.10.40", "name": "", "hostname": "", "active": true},
						{"ip": "192.168.10.41", "name": "bad\nname", "hostname": "fallback-host", "active": true}
					]
				}
			}
		}`))
	}))
	defer server.Close()

	api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
	clients, err := api.GetClients(context.Background())
	if err != nil {
		t.Fatalf("GetClients returned error: %v", err)
	}
	if len(requests) != 1 {
		t.Fatalf("requests = %v, want 1", requests)
	}
	want := map[string]string{
		"192.168.10.37": "Vaultwarden",
		"2001:db8::1":   "Vaultwarden",
		"fe80::1":       "Vaultwarden",
		"192.168.10.38": "laptop",
		"192.168.10.39": "Mapped",
		"192.168.10.41": "fallback-host",
	}
	if len(clients) != len(want) {
		t.Fatalf("clients = %+v, want %+v", clients, want)
	}
	for ip, name := range want {
		if clients[ip] != name {
			t.Errorf("clients[%q] = %q, want %q", ip, clients[ip], name)
		}
	}
}

func TestKeeneticRouterSpecificAPIGetClientsFallsBackToHotspot(t *testing.T) {
	t.Run("fallback on RCI error", func(t *testing.T) {
		var paths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			switch r.URL.Path {
			case "/rci/":
				_, _ = w.Write([]byte(`{"show":{"device-list":{"status":[{"status":"error","message":"unknown command"}]}}}`))
			case "/rci/show/ip/hotspot":
				_, _ = w.Write([]byte(`{"host":[{"ip":"192.168.1.5","name":"NAS","active":true}]}`))
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
		clients, err := api.GetClients(context.Background())
		if err != nil {
			t.Fatalf("GetClients error = %v", err)
		}
		if len(paths) != 2 || clients["192.168.1.5"] != "NAS" {
			t.Fatalf("paths=%v clients=%+v", paths, clients)
		}
	})

	t.Run("no fallback on auth error", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		api := &KeeneticRouterSpecificAPI{BaseURL: server.URL, Client: server.Client()}
		if _, err := api.GetClients(context.Background()); err == nil {
			t.Fatal("expected error on 401")
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1 (no fallback on 401)", calls)
		}
	})
}

func TestParseKeeneticClientsEdgeCases(t *testing.T) {
	for _, validEmpty := range []string{`{}`, `{"host":null}`, `{"host":[]}`} {
		got, err := ParseKeeneticClients([]byte(validEmpty))
		if err != nil || len(got) != 0 {
			t.Errorf("ParseKeeneticClients(%s) = (%v, %v), want empty map", validEmpty, got, err)
		}
	}
	for _, invalid := range []string{``, `[]`, `{"status":[{"status":"error"}]}`, `{"host":"bad"}`} {
		if _, err := ParseKeeneticClients([]byte(invalid)); err == nil {
			t.Errorf("ParseKeeneticClients(%s) succeeded, want error", invalid)
		}
	}
}
