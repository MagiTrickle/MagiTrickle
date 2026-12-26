package v1

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"magitrickle/api/v1/types"
	"magitrickle/utils/dnsJournal"
)

func captureCommand(t *testing.T, router http.Handler, method, body string) types.DNSCaptureRes {
	t.Helper()
	path := "/system/dns/capture"
	if method == http.MethodDelete {
		path = "/system/dns/queries"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var result types.DNSCaptureRes
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("%s %s = %d %q", method, path, w.Code, w.Body.String())
	}
	return result
}

func TestDNSCaptureSyncsStreams(t *testing.T) {
	journal := dnsJournal.New(10, 4)
	router := NewRouter(journalApp{journal: journal})
	srv := httptest.NewServer(router)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := srv.URL + "/dns/journal"
	first, second := openJournal(t, ctx, url, ""), openJournal(t, ctx, url, "")
	checkBoth := func(enabled bool) {
		t.Helper()
		for _, reader := range []*bufio.Reader{first, second} {
			if got := hello(t, readEvents(t, reader, 1)[0]); got.Size != 10 || got.Enabled != enabled || got.Resumed {
				t.Fatalf("hello=%+v want enabled=%v, resumed=false", got, enabled)
			}
		}
	}
	checkBoth(false)
	if got := captureCommand(t, router, "GET", ""); got.Enabled || got.Capacity != 10 || got.Cleared {
		t.Fatalf("opening two viewers should leave recording off: %+v", got)
	}
	if got := captureCommand(t, router, "PUT", `{"enabled":true}`); !got.Enabled || got.Capacity != 10 || got.Cleared {
		t.Fatalf("start: %+v", got)
	}
	checkBoth(true)
	journal.Add(journal.State().Epoch, dnsJournal.Entry{Name: "before.example"})
	last := readEvents(t, first, 1)[0]
	if last.id == "" || readEvents(t, second, 1)[0].id != last.id {
		t.Fatal("viewers did not receive the same entry")
	}
	if got := captureCommand(t, router, "DELETE", ""); !got.Cleared || !got.Enabled || got.Capacity != 10 {
		t.Fatalf("clear: %+v", got)
	}
	checkBoth(true)
	journal.Add(journal.State().Epoch, dnsJournal.Entry{Name: "after.example"})
	replay := readEvents(t, openJournal(t, ctx, url, last.id), 2)
	if h := hello(t, replay[0]); h.Resumed || !h.Enabled || !strings.Contains(replay[1].data, "after.example") {
		t.Fatalf("replay after clear: %+v", replay)
	}
	for _, reader := range []*bufio.Reader{first, second} {
		if e := readEvents(t, reader, 1)[0]; e.id != replay[1].id {
			t.Fatalf("different records after clear: %+v", e)
		}
	}
	if got := captureCommand(t, router, "PUT", `{"enabled":false}`); got.Enabled || got.Capacity != 10 {
		t.Fatalf("stop: %+v", got)
	}
	checkBoth(false)
	if h := hello(t, readEvents(t, openJournal(t, ctx, url, replay[1].id), 1)[0]); h.Resumed || h.Enabled || len(journal.Since(0)) != 0 {
		t.Fatalf("reconnect after stop: %+v", h)
	}
}

func TestDNSCaptureRejectsInvalidCommands(t *testing.T) {
	journal := dnsJournal.New(10, 0)
	router := NewRouter(journalApp{journal: journal})
	check := func(contentType, site, body string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/system/dns/capture", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Errorf("PUT %q: got %d, want %d", body, w.Code, status)
		}
	}
	for _, enabled := range []bool{false, true} {
		state := journal.SetRecording(enabled)
		journal.Add(state.Epoch, dnsJournal.Entry{Name: "preserve.example"})
		n := len(journal.Since(0))
		for _, body := range []string{
			"", "{}", "null", "[]", "true", `{"other":true}`, `{"Enabled":true}`, `{"enabled":null}`, `{"enabled":"false"}`, `{"enabled":1}`,
			`{"enabled":true,"extra":1}`, `{"enabled":false,"enabled":true}`, `{"enabled":false} {}`, `{"enabled":true`,
			`{"enabled":true}` + strings.Repeat(" ", 1024),
		} {
			check("application/json", "", body, 400)
		}
		check("text/plain", "", `{"enabled":true}`, 400)
		check("application/json", "cross-site", `{"enabled":false}`, 400)
		if journal.State() != state || len(journal.Since(0)) != n {
			t.Fatal("bad command changed recording or history")
		}
	}
	journal.Resize(0)
	check("application/json", "", `{"enabled":true}`, 409)
	if got := captureCommand(t, router, "GET", ""); got.Enabled || got.Capacity != 0 {
		t.Fatalf("capture disabled by config: %+v", got)
	}
}

type stalledJournalApp struct {
	journalApp
	started, release chan struct{}
}

func (a stalledJournalApp) MatchDNS([]string, []netip.Addr) []dnsJournal.Match {
	close(a.started)
	<-a.release
	return nil
}

func TestDNSCaptureClearDuringReplay(t *testing.T) {
	journal := dnsJournal.New(2, 1)
	journal.Add(journal.SetRecording(true).Epoch, dnsJournal.Entry{Name: "stale.example"})
	a := stalledJournalApp{journalApp{journal: journal}, make(chan struct{}), make(chan struct{})}
	srv := httptest.NewServer(NewRouter(a))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reader := openJournal(t, ctx, srv.URL+"/dns/journal", "")
	hello(t, readEvents(t, reader, 1)[0])
	select {
	case <-a.started:
	case <-ctx.Done():
		close(a.release)
		t.Fatal("no replay")
	}
	journal.Clear()
	close(a.release)
	if h := hello(t, readEvents(t, reader, 1)[0]); h.Resumed || !h.Enabled {
		t.Fatalf("expected a reset instead of the stale entry, got %+v", h)
	}
}
