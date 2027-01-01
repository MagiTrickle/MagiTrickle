package v1

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"magitrickle/api/v1/types"
	"magitrickle/app"
	"magitrickle/models"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/intID"
)

type handlerStubApp struct {
	app.Main
	groups          []*models.Group
	replaceErr      error
	addErr          error
	updateErr       error
	removeErr       error
	forceRemoveRet  *bool
	interfaces      []models.InterfaceInfo
	interfacesErr   error
	saveErr         error
	forceCommitErr  error
	forceCommits    int
	lastCommitType  string
	lastCommitTable string
	saves           int
	journal         *dnsJournal.Journal
}

func (a *handlerStubApp) DNSJournal() *dnsJournal.Journal { return a.journal }
func (a *handlerStubApp) Groups() []*models.Group         { return slices.Clone(a.groups) }
func (a *handlerStubApp) Group(id intID.ID) *models.Group {
	for _, g := range a.groups {
		if g.ID == id {
			return g
		}
	}
	return nil
}
func (a *handlerStubApp) ReplaceGroups(g []*models.Group) error {
	if a.replaceErr != nil {
		return a.replaceErr
	}
	a.groups = g
	return nil
}
func (a *handlerStubApp) AddGroup(g *models.Group) error {
	if a.addErr != nil {
		return a.addErr
	}
	a.groups = append(a.groups, g)
	return nil
}
func (a *handlerStubApp) UpdateGroup(id intID.ID, update func(*models.Group) (*models.Group, error)) (*models.Group, error) {
	if a.updateErr != nil {
		return nil, a.updateErr
	}
	for i, g := range a.groups {
		if g.ID == id {
			next, err := update(g)
			if err != nil {
				return nil, err
			}
			a.groups[i] = next
			return next, nil
		}
	}
	return nil, app.ErrGroupNotFound
}
func (a *handlerStubApp) RemoveGroup(id intID.ID) (bool, error) {
	if a.removeErr != nil {
		return false, a.removeErr
	}
	if a.forceRemoveRet != nil {
		return *a.forceRemoveRet, nil
	}
	for i, g := range a.groups {
		if g.ID == id {
			a.groups = slices.Delete(a.groups, i, i+1)
			return true, nil
		}
	}
	return false, nil
}
func (a *handlerStubApp) ListInterfaces() ([]models.InterfaceInfo, error) {
	return a.interfaces, a.interfacesErr
}
func (a *handlerStubApp) SaveConfig() error {
	a.saves++
	return a.saveErr
}
func (a *handlerStubApp) ForceCommitIPTables(nfType, table string) error {
	a.forceCommits++
	a.lastCommitType = nfType
	a.lastCommitTable = table
	return a.forceCommitErr
}

func doReq(router http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func TestSystemHandlers(t *testing.T) {
	a := &handlerStubApp{
		interfaces: []models.InterfaceInfo{{ID: "wg0", Name: "VPN"}},
	}
	router := NewRouter(a)

	// NetfilterDHook
	if w := doReq(router, http.MethodPost, "/system/hooks/netfilterd", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("bad netfilterd = %d", w.Code)
	}
	if w := doReq(router, http.MethodPost, "/system/hooks/netfilterd", `{"type":"iptables","table":"mangle"}`); w.Code != http.StatusOK || a.forceCommits != 1 || a.lastCommitType != "iptables" || a.lastCommitTable != "mangle" {
		t.Fatalf("ok netfilterd = %d commits=%d type=%q table=%q", w.Code, a.forceCommits, a.lastCommitType, a.lastCommitTable)
	}
	a.forceCommitErr = errors.New("xtables fail")
	if w := doReq(router, http.MethodPost, "/system/hooks/netfilterd", `{"type":"iptables","table":"mangle"}`); w.Code != http.StatusOK {
		t.Fatalf("netfilterd commit err = %d, want 200", w.Code)
	}

	// ListInterfaces
	w := doReq(router, http.MethodGet, "/system/interfaces", "")
	var ifaces types.InterfacesRes
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ifaces) != nil || len(ifaces.Interfaces) != 2 || ifaces.Interfaces[0].ID != "blackhole" || ifaces.Interfaces[1].Name != "VPN" {
		t.Fatalf("ListInterfaces = %d %s", w.Code, w.Body.String())
	}
	a.interfacesErr = errors.New("netlink fail")
	if w := doReq(router, http.MethodGet, "/system/interfaces", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("ListInterfaces err = %d, want 500", w.Code)
	}

	// SaveConfig
	if w := doReq(router, http.MethodPost, "/system/config/save", ""); w.Code != http.StatusOK || a.saves != 1 {
		t.Fatalf("SaveConfig = %d saves=%d", w.Code, a.saves)
	}
	a.saveErr = errors.New("ro fs")
	if w := doReq(router, http.MethodPost, "/system/config/save", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("SaveConfig err = %d, want 500", w.Code)
	}
}

func TestGroupsAndRulesCRUDHandlers(t *testing.T) {
	gid := intID.ID{0x01, 0x02, 0x03, 0x04}
	rid := intID.ID{0x0a, 0x0b, 0x0c, 0x0d}
	a := &handlerStubApp{
		groups: []*models.Group{{
			ID:        gid,
			Name:      "G1",
			Color:     "#112233",
			Interface: "wg0",
			Enable:    true,
			Priority:  models.DefaultGroupPriority,
			Rules:     []*models.Rule{{ID: rid, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}},
		}},
	}
	router := NewRouter(a)

	// GET /groups (without and with rules)
	w := doReq(router, http.MethodGet, "/groups", "")
	var gr types.GroupsRes
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &gr) != nil || len(*gr.Groups) != 1 || (*gr.Groups)[0].Rules != nil {
		t.Fatalf("GET /groups = %d %s", w.Code, w.Body.String())
	}
	w = doReq(router, http.MethodGet, "/groups?with_rules=true", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a.com") {
		t.Fatalf("GET /groups?with_rules=true = %d %s", w.Code, w.Body.String())
	}

	// PUT /groups validation, conflict, save error
	if w := doReq(router, http.MethodPut, "/groups", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /groups bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /groups nil = %d", w.Code)
	}
	a.replaceErr = app.ErrGroupIDConflict
	if w := doReq(router, http.MethodPut, "/groups", `{"groups":[{"name":"x"}]}`); w.Code != http.StatusConflict {
		t.Fatalf("PUT /groups conflict = %d", w.Code)
	}
	a.replaceErr = nil
	a.saveErr = errors.New("save fail")
	if w := doReq(router, http.MethodPut, "/groups?save=true", `{"groups":[{"id":"01020304","name":"G1","color":"#AABBCC","interface":"wg0","rules":[{"id":"0a0b0c0d","type":"domain","rule":"a.com","enable":true}]}]}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /groups save err = %d", w.Code)
	}
	a.saveErr = nil

	// POST /groups
	if w := doReq(router, http.MethodPost, "/groups", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("POST /groups bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPost, "/groups", `{"name":"x","priority":99999}`); w.Code != http.StatusBadRequest {
		t.Fatalf("POST /groups bad priority = %d", w.Code)
	}
	a.addErr = app.ErrGroupIDConflict
	if w := doReq(router, http.MethodPost, "/groups", `{"name":"G2"}`); w.Code != http.StatusConflict {
		t.Fatalf("POST /groups conflict = %d", w.Code)
	}
	a.addErr = nil
	a.saveErr = errors.New("save fail")
	if w := doReq(router, http.MethodPost, "/groups?save=true", `{"name":"G2"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("POST /groups save err = %d", w.Code)
	}
	a.saveErr = nil
	if w := doReq(router, http.MethodPost, "/groups?save=true", `{"name":"G3","enable":false}`); w.Code != http.StatusOK {
		t.Fatalf("POST /groups ok = %d %s", w.Code, w.Body.String())
	}

	// groupCtx errors
	if w := doReq(router, http.MethodGet, "/groups/notanid", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad groupID = %d", w.Code)
	}
	if w := doReq(router, http.MethodGet, "/groups/deadbeef", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing groupID = %d", w.Code)
	}

	// GET/PUT /groups/{id}
	if w := doReq(router, http.MethodGet, "/groups/01020304?with_rules=true", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a.com") {
		t.Fatalf("GET /groups/{id} = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /groups/{id} bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304", `{"id":"ffffffff","name":"mismatch"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /groups/{id} id mismatch = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304?save=true", `{"name":"G1-upd","interface":"wg1"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "G1-upd") {
		t.Fatalf("PUT /groups/{id} ok = %d %s", w.Code, w.Body.String())
	}
	a.saveErr = errors.New("save fail")
	if w := doReq(router, http.MethodPut, "/groups/01020304?save=true", `{"name":"G1-upd2"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /groups/{id} save fail = %d", w.Code)
	}
	a.saveErr = nil

	// Rules CRUD: GET /rules, PUT /rules, POST /rules, GET/PUT/DELETE /rules/{ruleID}
	if w := doReq(router, http.MethodGet, "/groups/01020304/rules", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a.com") {
		t.Fatalf("GET /rules = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /rules bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /rules nil = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules?save=true", `{"rules":[{"id":"0a0b0c0d","type":"domain","rule":"a.com","enable":true}]}`); w.Code != http.StatusOK {
		t.Fatalf("PUT /rules ok = %d %s", w.Code, w.Body.String())
	}
	a.saveErr = errors.New("ro")
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules?save=true", `{"rules":[{"id":"0a0b0c0d","type":"domain","rule":"a.com","enable":true}]}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /rules save err = %d", w.Code)
	}
	a.saveErr = nil

	if w := doReq(router, http.MethodPost, "/groups/01020304/rules", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("POST /rules bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPost, "/groups/01020304/rules?save=true", `{"id":"11111111","type":"domain","rule":"b.com","enable":true}`); w.Code != http.StatusOK {
		t.Fatalf("POST /rules ok = %d %s", w.Code, w.Body.String())
	}
	a.updateErr = app.ErrRuleIDConflict
	if w := doReq(router, http.MethodPost, "/groups/01020304/rules", `{"id":"11111111","type":"domain","rule":"b.com"}`); w.Code != http.StatusConflict {
		t.Fatalf("POST /rules conflict = %d", w.Code)
	}
	a.updateErr = nil
	a.saveErr = errors.New("ro")
	if w := doReq(router, http.MethodPost, "/groups/01020304/rules?save=true", `{"type":"domain","rule":"c.com"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("POST /rules save err = %d", w.Code)
	}
	a.saveErr = nil

	// ruleCtx errors
	if w := doReq(router, http.MethodGet, "/groups/01020304/rules/bad", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad ruleID = %d", w.Code)
	}
	if w := doReq(router, http.MethodGet, "/groups/01020304/rules/deadbeef", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing ruleID = %d", w.Code)
	}

	// GET/PUT/DELETE /rules/{ruleID}
	if w := doReq(router, http.MethodGet, "/groups/01020304/rules/0a0b0c0d", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a.com") {
		t.Fatalf("GET /rules/{id} = %d %s", w.Code, w.Body.String())
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules/0a0b0c0d", "{bad"); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /rules/{id} bad json = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules/0a0b0c0d", `{"id":"22222222","type":"domain","rule":"z.com"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT /rules/{id} mismatch = %d", w.Code)
	}
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules/0a0b0c0d?save=true", `{"type":"domain","rule":"a-new.com","enable":false}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a-new.com") {
		t.Fatalf("PUT /rules/{id} ok = %d %s", w.Code, w.Body.String())
	}
	a.saveErr = errors.New("ro")
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules/0a0b0c0d?save=true", `{"type":"domain","rule":"a-new2.com"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /rules/{id} save err = %d", w.Code)
	}
	a.saveErr = nil
	a.updateErr = errors.New("boom")
	if w := doReq(router, http.MethodPut, "/groups/01020304/rules/0a0b0c0d", `{"type":"domain","rule":"x.com"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("PUT /rules/{id} 500 = %d", w.Code)
	}
	a.updateErr = nil

	if w := doReq(router, http.MethodDelete, "/groups/01020304/rules/0a0b0c0d?save=true", ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE /rules/{id} = %d %s", w.Code, w.Body.String())
	}
	a.updateErr = errRuleNotFound
	if w := doReq(router, http.MethodDelete, "/groups/01020304/rules/11111111", ""); w.Code != http.StatusNotFound {
		t.Fatalf("DELETE /rules/{id} concurrent 404 = %d", w.Code)
	}
	a.updateErr = nil

	// DELETE /groups/{id}: error, concurrent 404, and success.
	a.removeErr = errors.New("remove fail")
	if w := doReq(router, http.MethodDelete, "/groups/01020304", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("DELETE /groups/{id} 500 = %d", w.Code)
	}
	a.removeErr = nil
	f := false
	a.forceRemoveRet = &f
	if w := doReq(router, http.MethodDelete, "/groups/01020304", ""); w.Code != http.StatusNotFound {
		t.Fatalf("DELETE /groups/{id} concurrent 404 = %d", w.Code)
	}
	a.forceRemoveRet = nil
	if w := doReq(router, http.MethodDelete, "/groups/01020304?save=true", ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE /groups/{id} ok = %d", w.Code)
	}
}

func TestDNSHandlersUnavailableAndEdgeCases(t *testing.T) {
	// journal == nil -> 503 on GetDNSCapture, SetDNSCapture, ClearDNSQueries
	router := NewRouter(&handlerStubApp{})
	if w := doReq(router, http.MethodGet, "/system/dns/capture", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET capture nil journal = %d, want 503", w.Code)
	}
	req := httptest.NewRequest(http.MethodPut, "/system/dns/capture", strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("PUT capture nil journal = %d, want 503", w.Code)
	}
	if w := doReq(router, http.MethodDelete, "/system/dns/queries", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE queries nil journal = %d, want 503", w.Code)
	}

	// ClearDNSQueries rejects cross-site
	req = httptest.NewRequest(http.MethodDelete, "/system/dns/queries", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE queries cross-site = %d, want 400", w.Code)
	}

	// parseLastEventID malformed values
	if c := parseLastEventID("no-colon"); c != (dnsJournal.Cursor{}) {
		t.Errorf("parseLastEventID(no-colon) = %+v", c)
	}
	if c := parseLastEventID("ep:notanumber"); c != (dnsJournal.Cursor{}) {
		t.Errorf("parseLastEventID(bad uint) = %+v", c)
	}
	if c := parseLastEventID("ep:42"); c.Epoch != "ep" || c.ID != 42 {
		t.Errorf("parseLastEventID(ep:42) = %+v", c)
	}

	// toDNSJournalEntryRes maps subscription match kind
	res := toDNSJournalEntryRes(dnsJournal.Entry{
		Matches: []dnsJournal.Match{{Subscription: true, ID: "11223344", Name: "Sub"}},
	}, dnsJournal.State{})
	if len(res.Matches) != 1 || res.Matches[0].Kind != "subscription" {
		t.Fatalf("toDNSJournalEntryRes matches = %+v", res.Matches)
	}

	// badRequestError.Unwrap
	inner := errors.New("inner")
	if !errors.Is(badRequestError{inner}, inner) {
		t.Error("badRequestError did not unwrap")
	}
}
