//go:build entware_kn

package interfaces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type errRoundTripper struct{}

func (errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: errReadCloser{}}, nil
}

type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errors.New("body read fail") }
func (errReadCloser) Close() error             { return nil }

func TestKeeneticRCIClientAndErrorPaths(t *testing.T) {
	// Default HTTP client rejects redirects and disables HTTP_PROXY.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer redirSrv.Close()

	client := newKeeneticHTTPClient()
	resp, err := client.Get(redirSrv.URL)
	if err != nil {
		t.Fatalf("Get redirect: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("client followed redirect: status=%d, want 302", resp.StatusCode)
	}

	// baseURL / httpClient nil-safety & trimming.
	var nilAPI *KeeneticRouterSpecificAPI
	if got := nilAPI.baseURL(); got != keeneticRCIBaseURL {
		t.Fatalf("nil baseURL = %q", got)
	}
	if got := (&KeeneticRouterSpecificAPI{BaseURL: "http://127.0.0.1:79/"}).baseURL(); got != "http://127.0.0.1:79" {
		t.Fatalf("trimmed baseURL = %q", got)
	}
	if nilAPI.httpClient() == nil {
		t.Fatal("nil httpClient() = nil")
	}

	// SetToken / DeleteToken FS error paths.
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	_ = os.WriteFile(blocker, []byte("x"), 0o600)
	apiErr := &KeeneticRouterSpecificAPI{TokenPath: filepath.Join(blocker, "tok")}
	if err := apiErr.SetToken("valid-token"); err == nil {
		t.Fatal("SetToken succeeded under regular file")
	}
	nonEmptyDir := filepath.Join(dir, "nonempty")
	_ = os.MkdirAll(nonEmptyDir, 0o700)
	_ = os.WriteFile(filepath.Join(nonEmptyDir, "child"), []byte("x"), 0o600)
	apiDelErr := &KeeneticRouterSpecificAPI{TokenPath: nonEmptyDir}
	if err := apiDelErr.DeleteToken(); err == nil {
		t.Fatal("DeleteToken succeeded on non-empty directory")
	}
	// readToken on directory returns read error.
	if _, err := apiDelErr.readToken(); err == nil {
		t.Fatal("readToken succeeded on directory")
	}
	// SetToken on valid path + HasToken + DeleteToken.
	apiOK := &KeeneticRouterSpecificAPI{TokenPath: filepath.Join(dir, "sub", "tok")}
	if err := apiOK.SetToken("tok-123\r\n"); err != nil || !apiOK.HasToken() {
		t.Fatalf("SetToken/HasToken failed: %v", err)
	}
	if err := apiOK.DeleteToken(); err != nil || apiOK.HasToken() {
		t.Fatalf("DeleteToken failed: %v", err)
	}

	// GetPolicies: non-200 status & oversized (>1 MiB) body.
	var status int
	var payload []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rci/show/ip/policy":
			w.WriteHeader(status)
			_, _ = w.Write(payload)
		case "/rci/show/interface":
			w.WriteHeader(status)
			_, _ = w.Write(payload)
		case "/rci/":
			w.WriteHeader(status)
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	rci := &KeeneticRouterSpecificAPI{
		BaseURL:   srv.URL,
		Client:    srv.Client(),
		TokenPath: filepath.Join(dir, "missing.tok"),
	}

	status = http.StatusInternalServerError
	if _, err := rci.GetPolicies(context.Background()); err == nil {
		t.Fatal("expected non-200 GetPolicies error")
	}
	status = http.StatusOK
	payload = bytes.Repeat([]byte(" "), keeneticPolicyBodyLimit+10)
	if _, err := rci.GetPolicies(context.Background()); err == nil {
		t.Fatal("expected oversized GetPolicies error")
	}
	// nil ctx works in doRCIRequest.
	payload = []byte(`{"Policy0":{"description":"VPN","mark":"fffffd00"}}`)
	if ps, err := rci.GetPolicies(nil); err != nil || len(ps) != 1 {
		t.Fatalf("GetPolicies(nil ctx) = (%+v, %v)", ps, err)
	}

	// interfaceList & interfaceSystemNames edge cases.
	if m, err := rci.interfaceSystemNames(nil); err != nil || len(m) != 0 {
		t.Fatalf("empty interfaceSystemNames = (%v, %v)", m, err)
	}
	status = http.StatusBadGateway
	if _, err := rci.interfaceList(); err == nil {
		t.Fatal("expected interfaceList non-200 error")
	}
	if _, err := rci.interfaceSystemNames([]string{"ISP"}); err == nil {
		t.Fatal("expected interfaceSystemNames non-200 error")
	}
	status = http.StatusOK
	payload = []byte("{bad")
	if _, err := rci.interfaceList(); err == nil {
		t.Fatal("expected interfaceList JSON error")
	}
	if _, err := rci.interfaceSystemNames([]string{"ISP"}); err == nil {
		t.Fatal("expected interfaceSystemNames JSON error")
	}
	// interfaceSystemNames truncates extra items and skips empty system-name.
	payload = []byte(`[{"show":{"interface":{"system-name":""}}},{"show":{"interface":{"system-name":"eth0"}}}]`)
	if m, err := rci.interfaceSystemNames([]string{"ISP"}); err != nil || len(m) != 0 {
		t.Fatalf("interfaceSystemNames extra/empty = (%v, %v)", m, err)
	}
	// interfaceList skips malformed entry values.
	payload = []byte(`{"ISP":"not-an-object","WG0":{"description":"VPN"}}`)
	if list, err := rci.interfaceList(); err != nil || len(list) != 1 {
		t.Fatalf("interfaceList partial = (%+v, %v)", list, err)
	}

	// SetToken rename failure over non-empty directory triggers cleanup of temp file.
	if err := apiDelErr.SetToken("valid-token"); err == nil {
		t.Fatal("SetToken over non-empty directory succeeded")
	}

	// doRCIRequest invalid URL error and interfaceSystemNames request error.
	badURLAPI := &KeeneticRouterSpecificAPI{BaseURL: "http://127.0.0.1:79\n", TokenPath: filepath.Join(dir, "missing.tok")}
	if _, err := badURLAPI.GetPolicies(context.Background()); err == nil {
		t.Fatal("expected invalid URL error")
	}
	if _, err := badURLAPI.interfaceSystemNames([]string{"ISP"}); err == nil {
		t.Fatal("expected interfaceSystemNames request error")
	}

	// GetPolicies body read error.
	readErrAPI := &KeeneticRouterSpecificAPI{
		BaseURL:   "http://127.0.0.1:79",
		Client:    &http.Client{Transport: errRoundTripper{}},
		TokenPath: filepath.Join(dir, "missing.tok"),
	}
	if _, err := readErrAPI.GetPolicies(context.Background()); err == nil {
		t.Fatal("expected GetPolicies read error")
	}

	// GetIfaceAliases: interfaceSystemNames failure, empty systemName, and alias == systemName / empty alias.
	var sysStatus int
	var ifaceBody, sysBody []byte
	aliasSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rci/show/interface" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(ifaceBody)
			return
		}
		w.WriteHeader(sysStatus)
		_, _ = w.Write(sysBody)
	}))
	defer aliasSrv.Close()
	aliasAPI := &KeeneticRouterSpecificAPI{BaseURL: aliasSrv.URL, Client: aliasSrv.Client(), TokenPath: filepath.Join(dir, "missing.tok")}
	ifaceBody = []byte(`{"A":{"description":""},"B":{"interface-name":"eth0"},"C":{"description":"WAN"},"D":{"description":"NoSys"}}`)
	sysStatus = http.StatusBadGateway
	if _, err := aliasAPI.GetIfaceAliases(); err == nil {
		t.Fatal("expected GetIfaceAliases system-name error")
	}
	sysStatus = http.StatusOK
	// A has no description or interface-name, so only B, C, D are queried.
	sysBody = []byte(`[{"show":{"interface":{"system-name":"eth0"}}},{"show":{"interface":{"system-name":"eth1"}}},{"show":{"interface":{"system-name":""}}}]`)
	aliases, err := aliasAPI.GetIfaceAliases()
	if err != nil || len(aliases) != 1 || aliases["eth1"] != "WAN" {
		t.Fatalf("GetIfaceAliases = (%v, %v), want map[eth1:WAN]", aliases, err)
	}

	// parseKeeneticPolicyMark direct edge cases: empty raw and malformed quoted string.
	if _, err := parseKeeneticPolicyMark(json.RawMessage("   ")); err == nil {
		t.Error("parseKeeneticPolicyMark accepted empty input")
	}
	if _, err := parseKeeneticPolicyMark(json.RawMessage(`"unterminated`)); err == nil {
		t.Error("parseKeeneticPolicyMark accepted malformed JSON string")
	}
}

func TestParseKeeneticPoliciesAllErrorBranches(t *testing.T) {
	tooMany := make(map[string]any, keeneticPolicyListLimit+1)
	for i := range keeneticPolicyListLimit + 1 {
		tooMany[fmt.Sprintf("Policy%d", i)] = map[string]any{}
	}
	tooManyJSON, _ := json.Marshal(tooMany)

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"oversized", bytes.Repeat([]byte("a"), keeneticPolicyBodyLimit+1)},
		{"invalid json", []byte("{")},
		{"null root", []byte("null")},
		{"rci status error", []byte(`{"status":[{"status":"error"}]}`)},
		{"too many policies", tooManyJSON},
		{"invalid policy id", []byte("{\"bad\\nid\":{}}")},
		{"policy not object", []byte(`{"Policy0":"str"}`)},
		{"invalid description type", []byte(`{"Policy0":{"description":123}}`)},
		{"description too long", []byte(`{"Policy0":{"description":"` + strings.Repeat("x", keeneticPolicyMaxNameSize+1) + `"}}`)},
		{"empty mark string", []byte(`{"Policy0":{"mark":""}}`)},
		{"invalid hex mark", []byte(`{"Policy0":{"mark":"zzzz"}}`)},
		{"negative numeric mark", []byte(`{"Policy0":{"mark":-1}}`)},
		{"overflow numeric mark", []byte(`{"Policy0":{"mark":99999999999999}}`)},
		{"empty policy bits", []byte(`{"Policy0":{"mark":"f0000000"}}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseKeeneticPolicies(tc.data); err == nil {
				t.Errorf("ParseKeeneticPolicies(%s) succeeded, want error", tc.name)
			}
		})
	}
}
