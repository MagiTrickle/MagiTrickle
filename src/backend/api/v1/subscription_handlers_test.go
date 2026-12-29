package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"magitrickle/api/v1/types"
	"magitrickle/app"
	"magitrickle/models"
	"magitrickle/utils/intID"
)

type subStubApp struct {
	app.Main
	subs       []*models.Subscription
	replaceErr error
	addErr     error
	removeErr  error
	syncRes    app.SubscriptionSyncResult
	syncChg    bool
	syncErr    error
	saveErr    error
	saves      int
}

func (a *subStubApp) Subscriptions() []*models.Subscription { return slices.Clone(a.subs) }
func (a *subStubApp) ReplaceSubscriptions(s []*models.Subscription) error {
	if a.replaceErr != nil {
		return a.replaceErr
	}
	a.subs = s
	return nil
}
func (a *subStubApp) AddSubscription(s *models.Subscription) error {
	if a.addErr != nil {
		return a.addErr
	}
	a.subs = append(a.subs, s)
	return nil
}
func (a *subStubApp) RemoveSubscriptionByID(id intID.ID) (bool, error) {
	if a.removeErr != nil {
		return false, a.removeErr
	}
	for i, s := range a.subs {
		if s.ID == id {
			a.subs = slices.Delete(a.subs, i, i+1)
			return true, nil
		}
	}
	return false, nil
}
func (a *subStubApp) SyncSubscriptionByID(context.Context, intID.ID, time.Time, string, *string) (app.SubscriptionSyncResult, bool, error) {
	return a.syncRes, a.syncChg, a.syncErr
}
func (a *subStubApp) SaveConfig() error {
	a.saves++
	return a.saveErr
}

func TestSubscriptionHandlers(t *testing.T) {
	sid := intID.ID{0xaa, 0xbb, 0xcc, 0xdd}
	rid := intID.ID{0x01, 0x02, 0x03, 0x04}
	a := &subStubApp{
		subs: []*models.Subscription{{
			ID:        sid,
			Name:      "Sub1",
			Interface: "wg0",
			URL:       "https://example.com/list.txt",
			Enable:    true,
			Priority:  models.DefaultSubscriptionPriority,
			Rules:     []*models.SubscriptionRule{{ID: rid, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}},
		}},
	}
	router := NewRouter(a)

	// GET /subscriptions
	w := doReq(router, http.MethodGet, "/subscriptions", "")
	var subsRes types.SubscriptionsRes
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &subsRes) != nil || len(*subsRes.Subscriptions) != 1 {
		t.Fatalf("GET /subscriptions = %d %s", w.Code, w.Body.String())
	}

	// PUT /subscriptions errors and duplicate ID renumbering
	for _, body := range []string{"{bad", `{}`, `{"subscriptions":[{"name":"x"}]}`} {
		if w := doReq(router, http.MethodPut, "/subscriptions", body); w.Code != http.StatusBadRequest {
			t.Errorf("PUT /subscriptions(%s) = %d, want 400", body, w.Code)
		}
	}
	a.replaceErr = app.ErrSubscriptionConflict
	if w := doReq(router, http.MethodPut, "/subscriptions", `{"subscriptions":[{"id":"aabbccdd","url":"https://example.com/a"}]}`); w.Code != http.StatusConflict {
		t.Fatalf("PUT /subscriptions conflict = %d", w.Code)
	}
	a.replaceErr = nil
	a.saveErr = errors.New("disk full")
	if w := doReq(router, http.MethodPut, "/subscriptions", `{"subscriptions":[{"id":"aabbccdd","url":"https://example.com/a"}]}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /subscriptions save err = %d", w.Code)
	}
	a.saveErr = nil
	// Duplicate IDs in PUT /subscriptions get renumbered cleanly
	dupBody := `{"subscriptions":[
		{"id":"aabbccdd","name":"s1","url":"https://example.com/1","enable":false,"interval":3600,"rules":[{"id":"01020304","type":"domain","rule":"a.com","enable":true}]},
		{"id":"aabbccdd","name":"s2","url":"https://example.com/2"}
	]}`
	if w := doReq(router, http.MethodPut, "/subscriptions", dupBody); w.Code != http.StatusOK || len(a.subs) != 2 || a.subs[0].ID == a.subs[1].ID {
		t.Fatalf("PUT /subscriptions dup = %d subs=%+v", w.Code, a.subs)
	}

	// POST /subscriptions
	for _, body := range []string{"{bad", `{"name":"no-url"}`, `{"url":"https://example.com/x","priority":99999}`} {
		if w := doReq(router, http.MethodPost, "/subscriptions", body); w.Code != http.StatusBadRequest {
			t.Errorf("POST /subscriptions(%s) = %d, want 400", body, w.Code)
		}
	}
	a.addErr = app.ErrSubscriptionConflict
	if w := doReq(router, http.MethodPost, "/subscriptions", `{"url":"https://example.com/x"}`); w.Code != http.StatusConflict {
		t.Fatalf("POST /subscriptions conflict = %d", w.Code)
	}
	a.addErr = nil
	a.saveErr = errors.New("ro")
	if w := doReq(router, http.MethodPost, "/subscriptions", `{"url":"https://example.com/x"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("POST /subscriptions save err = %d", w.Code)
	}
	a.saveErr = nil
	if w := doReq(router, http.MethodPost, "/subscriptions", `{"name":"new","url":"https://example.com/new"}`); w.Code != http.StatusOK {
		t.Fatalf("POST /subscriptions ok = %d %s", w.Code, w.Body.String())
	}

	// POST /subscriptions/{id}/sync: all error branches and success
	if w := doReq(router, http.MethodPost, "/subscriptions/bad/sync", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("sync bad id = %d", w.Code)
	}
	if w := doReq(router, http.MethodPost, "/subscriptions/aabbccdd/sync", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("sync bad json = %d", w.Code)
	}
	for _, tc := range []struct {
		err  error
		want int
	}{
		{app.ErrSubscriptionNotFound, http.StatusNotFound},
		{app.ErrSubscriptionInvalid, http.StatusBadRequest},
		{app.ErrSubscriptionFetch, http.StatusBadGateway},
		{app.ErrSubscriptionChanged, http.StatusConflict},
		{errors.New("other"), http.StatusInternalServerError},
	} {
		a.syncErr = tc.err
		if w := doReq(router, http.MethodPost, "/subscriptions/aabbccdd/sync", ""); w.Code != tc.want {
			t.Errorf("sync err=%v: got %d, want %d", tc.err, w.Code, tc.want)
		}
	}
	a.syncErr = nil
	a.syncRes = app.SubscriptionSyncResult{
		URL:        "https://example.com/1",
		LastUpdate: 1700000100,
		Rules:      []*models.SubscriptionRule{{ID: rid, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}},
	}
	// changed=false skips SaveConfig even if saveErr is set
	a.syncChg = false
	a.saveErr = errors.New("should not be called")
	if w := doReq(router, http.MethodPost, "/subscriptions/aabbccdd/sync", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"lastUpdate":1700000100`) {
		t.Fatalf("sync unchanged = %d %s", w.Code, w.Body.String())
	}
	// changed=true calls SaveConfig -> 500 on error, 200 on success
	a.syncChg = true
	if w := doReq(router, http.MethodPost, "/subscriptions/aabbccdd/sync", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("sync save err = %d, want 500", w.Code)
	}
	a.saveErr = nil
	if w := doReq(router, http.MethodPost, "/subscriptions/aabbccdd/sync", `{"url":"https://example.com/override"}`); w.Code != http.StatusOK {
		t.Fatalf("sync ok = %d %s", w.Code, w.Body.String())
	}

	// DELETE /subscriptions/{id}
	if w := doReq(router, http.MethodDelete, "/subscriptions/bad", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("delete bad id = %d", w.Code)
	}
	a.removeErr = errors.New("remove fail")
	if w := doReq(router, http.MethodDelete, "/subscriptions/aabbccdd", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete 500 = %d", w.Code)
	}
	a.removeErr = nil
	if w := doReq(router, http.MethodDelete, "/subscriptions/deadbeef", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete 404 = %d", w.Code)
	}
	a.saveErr = errors.New("ro")
	if w := doReq(router, http.MethodDelete, "/subscriptions/aabbccdd", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("delete save err = %d", w.Code)
	}
	a.saveErr = nil
	// Re-add and delete cleanly
	a.subs = append(a.subs, &models.Subscription{ID: sid, URL: "https://example.com/1"})
	if w := doReq(router, http.MethodDelete, "/subscriptions/aabbccdd", ""); w.Code != http.StatusOK {
		t.Fatalf("delete ok = %d", w.Code)
	}

	// GET /subscriptions/rules
	if w := doReq(router, http.MethodGet, "/subscriptions/rules", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("get rules missing url = %d", w.Code)
	}
	if w := doReq(router, http.MethodGet, "/subscriptions/rules?url=ftp://invalid", ""); w.Code != http.StatusBadGateway {
		t.Fatalf("get rules bad scheme = %d", w.Code)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("example.com\n1.2.3.4/32\n"))
	}))
	defer srv.Close()
	if w := doReq(router, http.MethodGet, "/subscriptions/rules?url="+srv.URL, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "example.com") {
		t.Fatalf("get rules ok = %d %s", w.Code, w.Body.String())
	}

	// SubscriptionFromReq ID mismatch
	otherID := intID.ID{9, 9, 9, 9}
	if _, err := SubscriptionFromReq(types.SubscriptionReq{ID: &otherID}, &models.Subscription{ID: sid}); err == nil {
		t.Error("SubscriptionFromReq accepted ID mismatch")
	}
}
