package v1

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"magitrickle/app"
	"magitrickle/models"
	"magitrickle/updater"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/intID"
)

type epochFlipJournalApp struct {
	app.Main
	journal *dnsJournal.Journal
	flipped bool
}

func (a *epochFlipJournalApp) DNSJournal() *dnsJournal.Journal { return a.journal }

func (a *epochFlipJournalApp) MatchDNS([]string, []netip.Addr) []dnsJournal.Match {
	if !a.flipped {
		a.flipped = true
		// Trigger epoch change mid-batch replay to exercise epoch mismatch break.
		a.journal.Clear()
	}
	return nil
}

type failingUpdateApp struct {
	app.Main
	mgr *updater.Manager
}

func (a failingUpdateApp) Updater() *updater.Manager { return a.mgr }

type raceGroupApp struct {
	app.Main
	group      *models.Group
	updateErr  error
	dropRules  bool
}

func (a *raceGroupApp) Group(id intID.ID) *models.Group {
	if a.group != nil && a.group.ID == id {
		return a.group
	}
	return nil
}

func (a *raceGroupApp) UpdateGroup(_ intID.ID, fn func(*models.Group) (*models.Group, error)) (*models.Group, error) {
	if a.updateErr != nil {
		return nil, a.updateErr
	}
	cur := a.group.Clone()
	if a.dropRules {
		cur.Rules = nil
	}
	return fn(cur)
}

func TestDNSJournalPingInvalidCursorEpochChangeAndUpdateStatusErr(t *testing.T) {
	// 1. parseLastEventID malformed values.
	for _, v := range []string{"", "nocolon", "epoch:notanumber", "epoch:-1"} {
		if c := parseLastEventID(v); c.Epoch != "" || c.ID != 0 {
			t.Errorf("parseLastEventID(%q) = %+v, want zero", v, c)
		}
	}

	// 2. SSE keepalive ": ping" is emitted when stream is idle.
	origPing := dnsJournalPing
	dnsJournalPing = 15 * time.Millisecond
	t.Cleanup(func() { dnsJournalPing = origPing })

	journal := dnsJournal.New(2)
	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reader := openJournal(t, ctx, srv.URL+"/dns/journal", "bad:cursor")
	sawPing := false
	for !sawPing {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before ping: %v", err)
		}
		if strings.TrimSpace(line) == ": ping" {
			sawPing = true
		}
	}

	// 3. Epoch change during batch replay breaks cleanly and emits a new hello.
	j2 := dnsJournal.New(2)
	ep := j2.SetRecording(true).Epoch
	j2.Add(ep, dnsJournal.Entry{Name: "a.test", Names: []string{"a.test"}})
	j2.Add(ep, dnsJournal.Entry{Name: "b.test", Names: []string{"b.test"}})
	srv2 := httptest.NewServer(NewRouter(&epochFlipJournalApp{journal: j2}))
	defer srv2.Close()

	r2 := openJournal(t, ctx, srv2.URL+"/dns/journal", "")
	// First hello + second hello after Clear() mid-batch.
	ev := readEvents(t, r2, 2)
	if ev[0].event != "hello" || ev[1].event != "hello" {
		t.Fatalf("events after mid-batch clear = %+v, want two hello events", ev)
	}

	// 4. Write errors on hello, ping, and capture status terminate handler cleanly.
	rec := httptest.NewRecorder()
	failW := &failingResponseWriter{ResponseWriter: rec, failAt: 1}
	NewRouter(journalApp{journal: dnsJournal.New(2)}).ServeHTTP(failW, httptest.NewRequest(http.MethodGet, "/dns/journal", nil))

	// Fail on 2nd write (": ping")
	failPingW := &failingResponseWriter{ResponseWriter: httptest.NewRecorder(), failAt: 2}
	NewRouter(journalApp{journal: dnsJournal.New(2)}).ServeHTTP(failPingW, httptest.NewRequest(http.MethodGet, "/dns/journal", nil))

	// Fail on 3rd write ("capture" when ring evicts entry 1 after client read it, so resumed==true and Dropped increases).
	jCap := dnsJournal.New(2)
	epCap := jCap.SetRecording(true).Epoch
	jCap.Add(epCap, dnsJournal.Entry{Name: "first.test"})
	secondWritten := make(chan struct{})
	failCapW := &failingResponseWriter{
		ResponseWriter: httptest.NewRecorder(),
		failAt:         3,
		onWrite: func(n int) {
			if n == 2 {
				close(secondWritten)
			}
		},
	}
	capDone := make(chan struct{})
	go func() {
		defer close(capDone)
		NewRouter(journalApp{journal: jCap}).ServeHTTP(failCapW, httptest.NewRequest(http.MethodGet, "/dns/journal", nil))
	}()
	<-secondWritten
	bigName := strings.Repeat("a", 400*1024)
	jCap.Add(epCap, dnsJournal.Entry{Name: bigName})
	jCap.Add(epCap, dnsJournal.Entry{Name: bigName})
	jCap.Add(epCap, dnsJournal.Entry{Name: bigName})
	select {
	case <-capDone:
	case <-time.After(2 * time.Second):
		t.Fatal("DNSJournal did not exit after capture write error")
	}

	// 5. GetUpdateStatus returns 500 when Updater.Status() fails (lock path is a directory).
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if err := os.MkdirAll(filepath.Join(tmp, "magitrickle", "update", "lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	NewRouter(failingUpdateApp{mgr: updater.New()}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system/update/status", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("GetUpdateStatus err code = %d, want 500", w.Code)
	}

	// 6. PutGroup UpdateGroup error, concurrent rule deletion in PutRule/DeleteRule, and empty subscriptionID direct calls.
	gid := intID.ID{1, 2, 3, 4}
	rid := intID.ID{5, 6, 7, 8}
	ra := &raceGroupApp{
		group: &models.Group{
			ID: gid, Name: "g", Color: "#ffffff", Interface: "wg0",
			Rules: []*models.Rule{{ID: rid, Type: models.RuleTypeDomain, Rule: "a.test", Enable: true}},
		},
		updateErr: errors.New("update failed"),
	}
	rtr := NewRouter(ra)
	w = httptest.NewRecorder()
	rtr.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/groups/"+gid.String()+"/rules", strings.NewReader(`{"rules":[]}`)))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("PutGroup error code = %d, want 500", w.Code)
	}

	ra.updateErr = nil
	ra.dropRules = true
	w = httptest.NewRecorder()
	rtr.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/groups/"+gid.String()+"/rules/"+rid.String(), strings.NewReader(`{"type":"domain","rule":"b.test","enable":true}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("PutRule concurrent delete code = %d, want 404", w.Code)
	}
	w = httptest.NewRecorder()
	rtr.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/groups/"+gid.String()+"/rules/"+rid.String(), nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("DeleteRule concurrent delete code = %d, want 404", w.Code)
	}

	h := NewHandler(ra)
	w = httptest.NewRecorder()
	h.SyncSubscription(w, httptest.NewRequest(http.MethodPost, "/subscriptions//sync", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("SyncSubscription empty id = %d, want 400", w.Code)
	}
	w = httptest.NewRecorder()
	h.DeleteSubscription(w, httptest.NewRequest(http.MethodDelete, "/subscriptions/", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DeleteSubscription empty id = %d, want 400", w.Code)
	}
}

type failingResponseWriter struct {
	http.ResponseWriter
	writes  int
	failAt  int
	onWrite func(int)
}

func (f *failingResponseWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.failAt == 0 || f.writes >= f.failAt {
		return 0, errors.New("broken pipe")
	}
	n, err := f.ResponseWriter.Write(p)
	if f.onWrite != nil {
		f.onWrite(f.writes)
	}
	return n, err
}

func (f *failingResponseWriter) Flush() {}
