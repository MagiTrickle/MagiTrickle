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
			}); err != nil {
				t.Fatalf("encode interface list: %v", err)
			}
		case "/rci/":
			systemNameRequests++
			if r.Method != http.MethodPost {
				t.Fatalf("system-name request method = %s, want POST", r.Method)
			}

			var requests []keeneticInterfaceSystemNameRequest
			if err := json.NewDecoder(r.Body).Decode(&requests); err != nil {
				t.Fatalf("decode system-name request: %v", err)
			}
			if len(requests) != 2 {
				t.Fatalf("system-name requests count = %d, want 2", len(requests))
			}

			responseByName := map[string]string{
				"Wireguard0": "nwg0",
				"Wireguard1": "nwg1",
			}
			response := make([]map[string]map[string]map[string]string, len(requests))
			for i, req := range requests {
				response[i] = map[string]map[string]map[string]string{
					"show": {
						"interface": {
							"system-name": responseByName[req.Show.Interface.Name],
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
		"rci status error":   `{"status":[{"status":"error"}]}`,
		"empty policy bits":  `{"Policy0":{"mark":"10000000"}}`,
		"mark over 32 bits":  `{"Policy0":{"mark":"100000000"}}`,
		"int over 32 bits":   `{"Policy0":{"mark":4294967296}}`,
		"negative mark":      `{"Policy0":{"mark":-1}}`,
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
