package v1

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"magitrickle/app"

	"magitrickle/api/v1/types"
	"magitrickle/models"
	"magitrickle/utils/intID"
)

func TestGroupFromReqKeepsClientIDs(t *testing.T) {
	groupID := intID.ID{1, 2, 3, 4}
	newRuleID := intID.ID{5, 6, 7, 8}
	existing := &models.Group{
		ID:    groupID,
		Rules: []*models.Rule{{ID: intID.ID{9, 9, 9, 9}, Rule: "old.com"}},
	}

	group, err := GroupFromReq(types.GroupReq{
		ID: &groupID,
		RulesReq: types.RulesReq{Rules: &[]types.RuleReq{
			{ID: &newRuleID, Rule: "new.com"},
			{Rule: "no-id.com"},
		}},
	}, existing)
	if err != nil {
		t.Fatal(err)
	}

	if group.ID != groupID {
		t.Errorf("group ID = %s, want %s", group.ID, groupID)
	}
	if group.Rules[0].ID != newRuleID {
		t.Errorf("new rule ID = %s, want client's %s", group.Rules[0].ID, newRuleID)
	}
	if group.Rules[1].ID.IsZero() {
		t.Error("rule without ID got a zero ID")
	}
	if existing.Rules[0].Rule != "old.com" || len(existing.Rules) != 1 {
		t.Error("existing group was modified")
	}
}

func TestGroupFromReqNewGroup(t *testing.T) {
	clientID := intID.ID{1, 2, 3, 4}

	group, err := GroupFromReq(types.GroupReq{ID: &clientID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != clientID {
		t.Errorf("group ID = %s, want client's %s", group.ID, clientID)
	}

	group, err = GroupFromReq(types.GroupReq{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if group.ID.IsZero() {
		t.Error("group without ID got a zero ID")
	}
}

func TestGroupFromReqRejectsIDMismatch(t *testing.T) {
	other := intID.ID{5, 6, 7, 8}

	if _, err := GroupFromReq(types.GroupReq{ID: &other}, &models.Group{ID: intID.ID{1, 2, 3, 4}}); err == nil {
		t.Fatal("GroupFromReq accepted a mismatched ID")
	}
}

func TestGroupFromReqPriority(t *testing.T) {
	existing := &models.Group{ID: intID.ID{1, 2, 3, 4}, Priority: 500}
	if group, err := GroupFromReq(types.GroupReq{}, nil); err != nil || group.Priority != models.DefaultGroupPriority {
		t.Errorf("new group without priority = %+v, %v, want the default one", group, err)
	}
	if group, err := GroupFromReq(types.GroupReq{}, existing); err != nil || group.Priority != 500 {
		t.Errorf("update without priority = %+v, %v, want it unchanged", group, err)
	}
	for _, priority := range []int{models.MinPriority, models.MaxPriority} {
		if group, err := GroupFromReq(types.GroupReq{Priority: &priority}, existing); err != nil || group.Priority != priority {
			t.Errorf("priority %d = %+v, %v", priority, group, err)
		}
	}
	for _, priority := range []int{-1, models.MinPriority - 1, models.MaxPriority + 1, 70000} {
		if _, err := GroupFromReq(types.GroupReq{Priority: &priority}, existing); err == nil {
			t.Errorf("GroupFromReq accepted priority %d", priority)
		}
	}
}

func TestSubscriptionFromReqPriority(t *testing.T) {
	existing := &models.Subscription{ID: intID.ID{1, 2, 3, 4}, Priority: 500}
	if sub, err := SubscriptionFromReq(types.SubscriptionReq{}, nil); err != nil || sub.Priority != models.DefaultSubscriptionPriority {
		t.Errorf("new subscription without priority = %+v, %v, want the default one", sub, err)
	}
	if sub, err := SubscriptionFromReq(types.SubscriptionReq{}, existing); err != nil || sub.Priority != 500 {
		t.Errorf("update without priority = %+v, %v, want it unchanged", sub, err)
	}
	for _, priority := range []int{models.MinPriority, models.MaxPriority} {
		if sub, err := SubscriptionFromReq(types.SubscriptionReq{Priority: &priority}, existing); err != nil || sub.Priority != priority {
			t.Errorf("priority %d = %+v, %v", priority, sub, err)
		}
	}
	for _, priority := range []int{-1, models.MinPriority - 1, models.MaxPriority + 1, 70000} {
		if _, err := SubscriptionFromReq(types.SubscriptionReq{Priority: &priority}, existing); err == nil {
			t.Errorf("SubscriptionFromReq accepted priority %d", priority)
		}
	}
}

func TestZeroIDFromRequestIsTreatedAsAbsent(t *testing.T) {
	var zero intID.ID

	group, err := GroupFromReq(types.GroupReq{
		ID:       &zero,
		RulesReq: types.RulesReq{Rules: &[]types.RuleReq{{ID: &zero, Rule: "a.com"}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if group.ID.IsZero() || group.Rules[0].ID.IsZero() {
		t.Errorf("zero ID from the request was kept: group %s, rule %s", group.ID, group.Rules[0].ID)
	}

	existing := &models.Group{ID: intID.ID{1, 2, 3, 4}}
	updated, err := GroupFromReq(types.GroupReq{ID: &zero}, existing)
	if err != nil {
		t.Fatalf("zero ID reported as a mismatch: %v", err)
	}
	if updated.ID != existing.ID {
		t.Errorf("group ID = %s, want %s", updated.ID, existing.ID)
	}
}

func TestRulesFromReqReusesUnchangedRules(t *testing.T) {
	kept := &models.Rule{ID: intID.ID{1}, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}
	edited := &models.Rule{ID: intID.ID{2}, Type: models.RuleTypeDomain, Rule: "b.com", Enable: true}
	existing := []*models.Rule{kept, edited}

	rules := RulesFromReq([]types.RuleReq{
		{ID: &edited.ID, Type: models.RuleTypeDomain, Rule: "b.org", Enable: true},
		{ID: &kept.ID, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true},
	}, existing)

	if rules[1] != kept {
		t.Error("unchanged rule was recreated")
	}
	if rules[0] == edited || rules[0].Rule != "b.org" || rules[0].ID != edited.ID {
		t.Errorf("edited rule = %+v, want a new object with the same ID", rules[0])
	}
	if edited.Rule != "b.com" {
		t.Error("existing rule was modified in place")
	}
}

func TestSubscriptionRuleFromReqReusesUnchangedRule(t *testing.T) {
	kept := &models.SubscriptionRule{ID: intID.ID{1}, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}
	existing := map[intID.ID]*models.SubscriptionRule{kept.ID: kept}

	same := SubscriptionRuleFromReq(types.SubscriptionRuleReq{ID: &kept.ID, Type: models.RuleTypeDomain, Rule: "a.com", Enable: true}, existing)
	if same != kept {
		t.Error("unchanged subscription rule was recreated")
	}
	off := SubscriptionRuleFromReq(types.SubscriptionRuleReq{ID: &kept.ID, Type: models.RuleTypeDomain, Rule: "a.com", Enable: false}, existing)
	if off == kept || off.Enable || off.ID != kept.ID || !kept.Enable {
		t.Errorf("changed subscription rule = %+v, want a new disabled copy", off)
	}
}

// saveFailingApp — app.Main, у которого не получается сохранить конфиг.
type saveFailingApp struct{ app.Main }

func (saveFailingApp) SaveConfig() error { return errors.New("disk is read-only") }

func TestSaveFailureIsReportedToClient(t *testing.T) {
	h := NewHandler(saveFailingApp{})

	for _, c := range []struct {
		query         string
		saveByDefault bool
		wantError     bool
	}{
		{"?save=true", false, true},
		{"", false, false},
		{"", true, true},
		{"?save=false", true, false},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/groups"+c.query, nil)
		ok := h.save(w, r, c.saveByDefault)
		if ok == c.wantError || (w.Code == http.StatusInternalServerError) != c.wantError {
			t.Errorf("query %q, default %v: ok %v, status %d; want error %v", c.query, c.saveByDefault, ok, w.Code, c.wantError)
		}
	}
}

func TestSubscriptionFetchInterfaceRoundTrip(t *testing.T) {
	sub, err := SubscriptionFromReq(types.SubscriptionReq{Name: "s", Interface: "nwg0", FetchInterface: "nwg1", URL: "https://example.com/list.txt"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sub.FetchInterface != "nwg1" {
		t.Fatalf("FetchInterface = %q, want nwg1", sub.FetchInterface)
	}
	if res := RespFromSubscription(sub, false); res.FetchInterface != "nwg1" {
		t.Fatalf("response FetchInterface = %q, want nwg1", res.FetchInterface)
	}
}

func TestRespFromSubscriptionReportsLastCheck(t *testing.T) {
	sub := &models.Subscription{
		ID:         intID.ID{1, 2, 3, 4},
		URL:        "https://example.com/list.txt",
		LastUpdate: 1700000000,
	}
	if got := RespFromSubscription(sub, false).LastUpdate; got != 1700000000 {
		t.Fatalf("without LastCheck: LastUpdate = %d, want 1700000000", got)
	}
	sub.LastCheck = 1700000900
	if got := RespFromSubscription(sub, false).LastUpdate; got != 1700000900 {
		t.Fatalf("with LastCheck: LastUpdate = %d, want 1700000900", got)
	}
}

func TestSubscriptionFromReqResetsTimestampsOnURLChange(t *testing.T) {
	id := intID.ID{1, 2, 3, 4}
	existing := &models.Subscription{
		ID:         id,
		URL:        "https://old.example/list.txt",
		LastUpdate: 1700000000,
		LastCheck:  1700000500,
	}
	reqLastUpdate := uint32(1700000500)

	same, err := SubscriptionFromReq(types.SubscriptionReq{
		ID:         &id,
		URL:        existing.URL,
		LastUpdate: &reqLastUpdate,
	}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if same.LastUpdate != 1700000500 || same.LastCheck != 1700000500 {
		t.Fatalf("unchanged URL timestamps = (%d, %d), want (1700000500, 1700000500)", same.LastUpdate, same.LastCheck)
	}

	changedNoTimestamp, err := SubscriptionFromReq(types.SubscriptionReq{
		ID:  &id,
		URL: "https://new.example/list.txt",
	}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if changedNoTimestamp.LastUpdate != 0 || changedNoTimestamp.LastCheck != 0 {
		t.Fatalf("changed URL without timestamp = (%d, %d), want (0, 0)", changedNoTimestamp.LastUpdate, changedNoTimestamp.LastCheck)
	}

	fresh := uint32(1700001000)
	changedWithTimestamp, err := SubscriptionFromReq(types.SubscriptionReq{
		ID:         &id,
		URL:        "https://new.example/list.txt",
		LastUpdate: &fresh,
	}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if changedWithTimestamp.LastUpdate != fresh || changedWithTimestamp.LastCheck != 0 {
		t.Fatalf("changed URL with fresh timestamp = (%d, %d), want (%d, 0)", changedWithTimestamp.LastUpdate, changedWithTimestamp.LastCheck, fresh)
	}
}

func TestSubscriptionFromReqBodyHashLifecycle(t *testing.T) {
	id := intID.ID{1, 2, 3, 4}
	ruleID := intID.ID{9, 8, 7, 6}
	hash := [32]byte{0xaa, 0xbb, 0xcc}
	existing := &models.Subscription{
		ID:       id,
		URL:      "https://example.com/list.txt",
		BodyHash: hash,
		Rules: []*models.SubscriptionRule{
			{ID: ruleID, Rule: "a.example", Type: models.RuleTypeNamespace, Enable: true},
		},
	}

	// Metadata-only edit (nil rules) preserves BodyHash.
	metaOnly, err := SubscriptionFromReq(types.SubscriptionReq{ID: &id, Name: "renamed", URL: existing.URL}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if metaOnly.BodyHash != hash {
		t.Fatalf("meta-only edit cleared BodyHash: got %x", metaOnly.BodyHash)
	}

	// Toggling Enable/Type on the same rule patterns preserves BodyHash.
	sameRules := []types.SubscriptionRuleReq{{ID: &ruleID, Rule: "a.example", Type: models.RuleTypeDomain, Enable: false}}
	overrideEdit, err := SubscriptionFromReq(types.SubscriptionReq{
		ID: &id, URL: existing.URL, SubscriptionRulesReq: types.SubscriptionRulesReq{Rules: &sameRules},
	}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if overrideEdit.BodyHash != hash {
		t.Fatalf("override edit cleared BodyHash: got %x", overrideEdit.BodyHash)
	}

	// Adding/removing/renaming a rule clears BodyHash so next sync re-parses from upstream.
	editedRules := []types.SubscriptionRuleReq{{ID: &ruleID, Rule: "b.example", Type: models.RuleTypeNamespace, Enable: true}}
	ruleEdit, err := SubscriptionFromReq(types.SubscriptionReq{
		ID: &id, URL: existing.URL, SubscriptionRulesReq: types.SubscriptionRulesReq{Rules: &editedRules},
	}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if ruleEdit.BodyHash != ([32]byte{}) {
		t.Fatalf("rule edit kept BodyHash: got %x", ruleEdit.BodyHash)
	}

	// Changing URL clears BodyHash.
	urlEdit, err := SubscriptionFromReq(types.SubscriptionReq{ID: &id, URL: "https://other.example/list.txt"}, existing)
	if err != nil {
		t.Fatal(err)
	}
	if urlEdit.BodyHash != ([32]byte{}) {
		t.Fatalf("URL change kept BodyHash: got %x", urlEdit.BodyHash)
	}
}

type priorityTestApp struct {
	app.Main
	groups []*models.Group
	subs   []*models.Subscription
}

func (a *priorityTestApp) Groups() []*models.Group              { return a.groups }
func (a *priorityTestApp) ReplaceGroups(g []*models.Group) error { a.groups = g; return nil }
func (a *priorityTestApp) Subscriptions() []*models.Subscription { return a.subs }
func (a *priorityTestApp) ReplaceSubscriptions(s []*models.Subscription) error {
	a.subs = s
	return nil
}
func (a *priorityTestApp) SaveConfig() error { return nil }

func TestPutGroupsAndSubscriptionsPriority(t *testing.T) {
	groupID := intID.ID{1, 2, 3, 4}
	subID := intID.ID{5, 6, 7, 8}
	a := &priorityTestApp{
		groups: []*models.Group{{ID: groupID, Name: "g", Interface: "wg0", Priority: 450}},
		subs:   []*models.Subscription{{ID: subID, Name: "s", Interface: "wg0", URL: "https://example.com/list.txt", Priority: 250}},
	}
	h := NewHandler(a)

	// Обновление без поля priority сохраняет прежнее значение.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPut, "/groups", strings.NewReader(`{"groups":[{"id":"01020304","name":"g2","interface":"wg0"}]}`))
	h.PutGroups(w, r)
	if w.Code != http.StatusOK || a.groups[0].Priority != 450 {
		t.Fatalf("PUT /groups without priority = %d, priority %d, want 200 and 450", w.Code, a.groups[0].Priority)
	}

	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPut, "/subscriptions?save=false", strings.NewReader(`{"subscriptions":[{"id":"05060708","name":"s2","interface":"wg0","url":"https://example.com/list.txt"}]}`))
	h.PutSubscriptions(w, r)
	if w.Code != http.StatusOK || a.subs[0].Priority != 250 {
		t.Fatalf("PUT /subscriptions without priority = %d, priority %d, want 200 and 250", w.Code, a.subs[0].Priority)
	}

	// Невалидные приоритеты (включая < 0 и > 65535) отклоняются с доменной ошибкой 400.
	for _, priority := range []int{-1, 0, 1000, 70000} {
		w = httptest.NewRecorder()
		body := fmt.Sprintf(`{"groups":[{"id":"01020304","name":"g","interface":"wg0","priority":%d}]}`, priority)
		h.PutGroups(w, httptest.NewRequest(http.MethodPut, "/groups", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "must be between") {
			t.Errorf("PUT /groups priority %d = %d %q, want 400 with range message", priority, w.Code, w.Body.String())
		}

		w = httptest.NewRecorder()
		body = fmt.Sprintf(`{"subscriptions":[{"id":"05060708","name":"s","interface":"wg0","url":"https://example.com/list.txt","priority":%d}]}`, priority)
		h.PutSubscriptions(w, httptest.NewRequest(http.MethodPut, "/subscriptions?save=false", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "must be between") {
			t.Errorf("PUT /subscriptions priority %d = %d %q, want 400 with range message", priority, w.Code, w.Body.String())
		}
	}
	if a.groups[0].Priority != 450 || a.subs[0].Priority != 250 {
		t.Errorf("rejected requests mutated stored priorities: group=%d sub=%d", a.groups[0].Priority, a.subs[0].Priority)
	}
}
