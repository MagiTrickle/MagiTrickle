//go:build entware_kn

package v1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"magitrickle/api/v1/types"
	"magitrickle/app"
	"magitrickle/models"
)

type fakeKeeneticApp struct {
	app.Main
	policies   []models.KeeneticPolicy
	listErr    error
	status     models.KeeneticPolicyStatus
	setErr     error
	lastSet    models.AppConfigKeeneticPolicy
	token      string
	tokenErr   error
}

func (f *fakeKeeneticApp) ListKeeneticPolicies(context.Context) ([]models.KeeneticPolicy, error) {
	return f.policies, f.listErr
}

func (f *fakeKeeneticApp) KeeneticPolicyStatus() models.KeeneticPolicyStatus {
	return f.status
}

func (f *fakeKeeneticApp) SetKeeneticPolicy(_ context.Context, settings models.AppConfigKeeneticPolicy) (models.KeeneticPolicyStatus, error) {
	f.lastSet = settings
	return f.status, f.setErr
}

func (f *fakeKeeneticApp) HasKeeneticRCIToken() bool {
	return f.token != ""
}

func (f *fakeKeeneticApp) SetKeeneticRCIToken(token string) error {
	if f.tokenErr != nil {
		return f.tokenErr
	}
	f.token = token
	return nil
}

func (f *fakeKeeneticApp) DeleteKeeneticRCIToken() error {
	if f.tokenErr != nil {
		return f.tokenErr
	}
	f.token = ""
	return nil
}

func TestKeeneticPolicyEndpoints(t *testing.T) {
	fa := &fakeKeeneticApp{
		policies: []models.KeeneticPolicy{
			{ID: "Policy0", Name: "VPN", Mark: 0xffffd00, Available: true},
			{ID: "Policy1", Name: "Unready", Available: false},
		},
		status: models.KeeneticPolicyStatus{
			Settings: models.AppConfigKeeneticPolicy{Enabled: true, PolicyID: "Policy0", Mode: "include"},
			Runtime:  models.KeeneticPolicyRuntime{State: "ready"},
		},
	}
	router := NewRouter(fa)

	// GET /keenetic/policies
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/keenetic/policies", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /keenetic/policies status = %d", rec.Code)
	}
	var listRes types.KeeneticPoliciesRes
	if err := json.Unmarshal(rec.Body.Bytes(), &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Policies) != 2 || listRes.Policies[0].ID != "Policy0" || !listRes.Policies[0].Available || listRes.Policies[1].Available {
		t.Fatalf("unexpected policies response: %+v", listRes)
	}

	// GET /keenetic/policies RCI failure -> 502
	fa.listErr = app.ErrKeeneticRCIUnavailable
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/keenetic/policies", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("GET /keenetic/policies on RCI failure = %d, want 502", rec.Code)
	}
	fa.listErr = nil

	// GET /keenetic/policy
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/keenetic/policy", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /keenetic/policy status = %d", rec.Code)
	}
	var stRes types.KeeneticPolicyStatusRes
	if err := json.Unmarshal(rec.Body.Bytes(), &stRes); err != nil {
		t.Fatal(err)
	}
	if !stRes.Settings.Enabled || stRes.Settings.PolicyID != "Policy0" || stRes.Runtime.State != "ready" {
		t.Fatalf("unexpected status response: %+v", stRes)
	}

	// PUT /keenetic/policy validation errors -> 400
	for _, body := range []string{
		`{}`,
		`{"enabled":true,"policy_id":"Policy0","mode":"bad"}`,
		`{"enabled":true,"policy_id":"Policy0","mode":"include","extra":1}`,
		`{"enabled":true,"policy_id":"Policy0","mode":"include"}{}`,
	} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/keenetic/policy", bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s status = %d, want 400", body, rec.Code)
		}
	}

	// PUT /keenetic/policy success -> 200
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/keenetic/policy", bytes.NewBufferString(`{"enabled":true,"policy_id":"Policy0","mode":"exclude"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid status = %d", rec.Code)
	}
	if fa.lastSet.Mode != "exclude" || fa.lastSet.PolicyID != "Policy0" {
		t.Fatalf("lastSet = %+v", fa.lastSet)
	}

	// PUT /keenetic/policy persistence failure -> 500 with applied:true and PERSISTENCE_FAILED
	fa.setErr = &app.KeeneticPolicyApplyError{
		Code:   app.KeeneticPolicyErrCodePersistence,
		Status: fa.status,
		Err:    errors.New("disk full"),
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/keenetic/policy", bytes.NewBufferString(`{"enabled":true,"policy_id":"Policy0","mode":"include"}`)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT persistence fail status = %d, want 500", rec.Code)
	}
	var errRes types.KeeneticPolicyApplyErrorRes
	if err := json.Unmarshal(rec.Body.Bytes(), &errRes); err != nil {
		t.Fatal(err)
	}
	if errRes.Code != "PERSISTENCE_FAILED" || !errRes.Applied || errRes.Runtime.State != "ready" {
		t.Fatalf("unexpected persistence error response: %+v", errRes)
	}

	// GET/PUT/DELETE /keenetic/token
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/keenetic/token", nil))
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"configured":false`)) {
		t.Fatalf("GET /keenetic/token = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/keenetic/token", bytes.NewBufferString(`{"token":"my-rci-token"}`)))
	if rec.Code != http.StatusOK || fa.token != "my-rci-token" || !bytes.Contains(rec.Body.Bytes(), []byte(`"configured":true`)) {
		t.Fatalf("PUT /keenetic/token = %d %s (stored=%q)", rec.Code, rec.Body.String(), fa.token)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("my-rci-token")) {
		t.Fatal("PUT /keenetic/token response must not echo token")
	}

	fa.tokenErr = app.ErrKeeneticRCITokenInvalid
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/keenetic/token", bytes.NewBufferString(`{"token":"bad token"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid token = %d, want 400", rec.Code)
	}
	fa.tokenErr = nil

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/keenetic/token", nil))
	if rec.Code != http.StatusOK || fa.token != "" || !bytes.Contains(rec.Body.Bytes(), []byte(`"configured":false`)) {
		t.Fatalf("DELETE /keenetic/token = %d %s", rec.Code, rec.Body.String())
	}
}
