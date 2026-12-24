package v1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"magitrickle/app"
	"magitrickle/models"
)

type dnsProxyTestApp struct {
	app.Main
	status models.DNSProxyStatus
	err    error
	calls  int
}

func (a *dnsProxyTestApp) DNSProxyStatus() models.DNSProxyStatus { return a.status }
func (a *dnsProxyTestApp) SetDNSProxySettings(_ context.Context, s models.DNSProxyInterceptionSettings, revision string) (models.DNSProxyStatus, error) {
	a.calls++
	return a.status, a.err
}

func TestDNSProxySettingsAPI(t *testing.T) {
	a := &dnsProxyTestApp{status: models.DNSProxyStatus{Revision: "current", Settings: models.DNSProxyInterceptionSettings{InterceptExclude: []string{}}, Runtime: models.DNSProxyRuntime{Mode: "proxy"}}}
	router := NewRouter(a)
	call := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		request := httptest.NewRequest(method, "/system/dns/proxy", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(r, request)
		return r
	}
	if res := call("GET", ""); res.Code != 200 || !strings.Contains(res.Body.String(), `"interceptExclude":[]`) {
		t.Fatalf("GET=%d %s", res.Code, res.Body.String())
	}
	for _, body := range []string{`{}`, `null`, `{"settings":{"interceptAll":true,"interceptExclude":[]}}`, `{"settings":{"interceptAll":null,"interceptExclude":[]},"revision":"v"}`, `{"settings":{"interceptAll":true,"interceptExclude":null},"revision":"v"}`, `{"settings":{"interceptAll":true,"interceptExclude":[],"unknown":true},"revision":"v"}`, `{"settings":{"interceptAll":true,"interceptExclude":[]},"revision":"v"} {}`, `{"settings":{"interceptAll":true,"interceptExclude":[]},"revision":"` + strings.Repeat("a", 17000) + `"}`} {
		if res := call("PUT", body); res.Code != http.StatusBadRequest {
			t.Fatalf("invalid body status=%d", res.Code)
		}
	}
	if a.calls != 0 {
		t.Fatal("invalid request reached controller")
	}
	const valid = `{"settings":{"interceptAll":true,"interceptExclude":["192.0.2.2"]},"revision":"current"}`
	for _, tc := range []struct {
		contentType, origin, site string
		want                      int
	}{
		{"", "", "", 415}, {"text/plain", "", "", 415},
		{"application/json", "https://another.example", "cross-site", 403},
		{"application/json", "", "cross-site", 403},
		{"application/json; charset=utf-8", "http://example.com", "same-origin", 200},
	} {
		req := httptest.NewRequest("PUT", "/system/dns/proxy", strings.NewReader(valid))
		req.Header.Set("Content-Type", tc.contentType)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Sec-Fetch-Site", tc.site)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != tc.want || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("request boundary %+v: %d %s", tc, res.Code, res.Body.String())
		}
	}
	// Vite forwards a same-origin request with changeOrigin:true: its Host is
	// the backend target while the browser Origin remains the development UI.
	proxied := httptest.NewRequest("PUT", "/system/dns/proxy", strings.NewReader(valid))
	proxied.Host = "localhost:6969"
	proxied.Header.Set("Origin", "http://localhost:5173")
	proxied.Header.Set("Sec-Fetch-Site", "same-origin")
	proxied.Header.Set("Content-Type", "application/json")
	proxiedResponse := httptest.NewRecorder()
	router.ServeHTTP(proxiedResponse, proxied)
	if proxiedResponse.Code != http.StatusOK {
		t.Fatalf("same-origin proxy request rejected: %d %s", proxiedResponse.Code, proxiedResponse.Body.String())
	}
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		applied bool
	}{
		{nil, 200, "", false},
		{app.ErrDNSProxyInvalid, 400, "INVALID_SETTINGS", false},
		{app.ErrDNSProxyRevision, 409, "REVISION_CONFLICT", false},
		{app.ErrDNSProxyBusy, 503, "BUSY", false},
		{&app.DNSProxyApplyError{Code: "APPLY_FAILED", Err: errors.New("restore failed")}, 500, "APPLY_FAILED", false},
		{&app.DNSProxyApplyError{Code: "PERSISTENCE_FAILED", Applied: true, Err: errors.New("disk full")}, 500, "PERSISTENCE_FAILED", true},
	} {
		a.err = tc.err
		res := call("PUT", valid)
		if res.Code != tc.status {
			t.Fatalf("status=%d want=%d body=%s", res.Code, tc.status, res.Body.String())
		}
		if tc.err != nil {
			var got DNSProxySettingsError
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != tc.code || got.Applied != tc.applied || got.Revision != "current" {
				t.Fatalf("error response=%+v", got)
			}
			if got.Error == "" || strings.Contains(res.Body.String(), `"message"`) {
				t.Fatal("error message does not match shared WebUI contract")
			}
		}
	}
}
