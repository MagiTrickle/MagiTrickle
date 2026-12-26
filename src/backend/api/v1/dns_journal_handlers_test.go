package v1

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"magitrickle/api/v1/types"
	"magitrickle/app"
	"magitrickle/utils/dnsJournal"
)

type journalApp struct {
	app.Main
	journal *dnsJournal.Journal
}

func (a journalApp) DNSJournal() *dnsJournal.Journal { return a.journal }

// MatchDNS делает вид, что сейчас правила есть для rematched.example и 155.133.230.5.
func (a journalApp) MatchDNS(names []string, addrs []netip.Addr) []dnsJournal.Match {
	for _, name := range names {
		if name == "rematched.example" {
			return []dnsJournal.Match{{ID: "0c0c0c0c", Name: "Now", Domain: name}}
		}
	}
	for _, addr := range addrs {
		if addr == netip.MustParseAddr("155.133.230.5") {
			return []dnsJournal.Match{{ID: "2410cbbd", Name: "Subnet", RuleType: "subnet", Rule: "155.133.224.0/19", Domain: addr.String()}}
		}
	}
	return nil
}

type sseEvent struct {
	id, event, data string
}

// readEvents читает события потока, пока не наберёт n штук.
func readEvents(t *testing.T, reader *bufio.Reader, n int) []sseEvent {
	t.Helper()
	var events []sseEvent
	var current sseEvent
	for len(events) < n {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended after %d events: %v", len(events), err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "":
			if current.event != "" {
				events = append(events, current)
			}
			current = sseEvent{}
		case strings.HasPrefix(line, "id: "):
			current.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			current.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			current.data = strings.TrimPrefix(line, "data: ")
		}
	}
	return events
}

func openJournal(t *testing.T, ctx context.Context, url, lastEventID string) *bufio.Reader {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	return bufio.NewReader(resp.Body)
}

func hello(t *testing.T, e sseEvent) types.DNSJournalHelloRes {
	t.Helper()
	if e.event != "hello" {
		t.Fatalf("first event is %q, want hello", e.event)
	}
	var res types.DNSJournalHelloRes
	if err := json.Unmarshal([]byte(e.data), &res); err != nil {
		t.Fatal(err)
	}
	checkCapture(t, e.data, res.DNSCaptureRes)
	if res.Size != res.Capacity || res.Cleared {
		t.Fatalf("invalid hello: %+v", res)
	}
	return res
}

func TestDNSJournalStream(t *testing.T) {
	journal := dnsJournal.New(4)
	epoch := journal.SetRecording(true).Epoch
	journal.Add(epoch, dnsJournal.Entry{Name: "before.example"})

	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()
	url := srv.URL + "/dns/journal"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Две вкладки одновременно получают и буфер, и новые записи.
	first := openJournal(t, ctx, url, "")
	second := openJournal(t, ctx, url, "")
	for _, reader := range []*bufio.Reader{first, second} {
		events := readEvents(t, reader, 2)
		if h := hello(t, events[0]); !h.Enabled || h.Count != 1 || h.Resumed {
			t.Fatalf("hello = %+v", h)
		}
		var entry types.DNSJournalEntryRes
		if err := json.Unmarshal([]byte(events[1].data), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Name != "before.example" {
			t.Fatalf("buffered entry = %+v", entry)
		}
	}

	journal.Add(epoch, dnsJournal.Entry{Name: "live.example"})
	var lastID string
	for _, reader := range []*bufio.Reader{first, second} {
		events := readEvents(t, reader, 1)
		if events[0].event != "entry" || !strings.Contains(events[0].data, "live.example") {
			t.Fatalf("live event = %+v", events[0])
		}
		lastID = events[0].id
	}

	// Переподключение продолжает с последнего полученного события.
	journal.Add(epoch, dnsJournal.Entry{Name: "missed.example"})
	resumed := readEvents(t, openJournal(t, ctx, url, lastID), 2)
	if h := hello(t, resumed[0]); !h.Resumed {
		t.Fatal("reconnect with a known Last-Event-ID must resume")
	}
	if !strings.Contains(resumed[1].data, "missed.example") {
		t.Fatalf("resumed stream starts with %+v", resumed[1])
	}

	// ID прежнего запуска сервера: клиент должен начать заново.
	restarted := readEvents(t, openJournal(t, ctx, url, "deadbeef:2"), 2)
	if h := hello(t, restarted[0]); h.Resumed {
		t.Fatal("Last-Event-ID from another epoch must not resume")
	}
	if !strings.Contains(restarted[1].data, "before.example") {
		t.Fatalf("restarted stream starts with %+v", restarted[1])
	}
}

func TestDNSJournalLimitsSubscribers(t *testing.T) {
	journal := dnsJournal.New(1)
	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	readEvents(t, openJournal(t, ctx, srv.URL+"/dns/journal", ""), 1)
	resp, err := http.Get(srv.URL + "/dns/journal")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", resp.StatusCode)
	}
}

// Записи из буфера при подключении сопоставляются с правилами заново: и
// добавленное после запроса правило, и удалённое видны после переподключения.
func TestDNSJournalRematchesBacklog(t *testing.T) {
	journal := dnsJournal.New(4)
	epoch := journal.SetRecording(true).Epoch
	journal.Add(epoch, dnsJournal.Entry{Name: "rematched.example", Names: []string{"rematched.example"}})
	journal.Add(epoch, dnsJournal.Entry{
		Name:  "subnet.example",
		Names: []string{"subnet.example"},
		Addrs: []netip.Addr{netip.MustParseAddr("155.133.230.5")},
	})
	journal.Add(epoch, dnsJournal.Entry{
		Name:    "removed.example",
		Names:   []string{"removed.example"},
		Matches: []dnsJournal.Match{{ID: "1a2b3c4e", Name: "Old"}},
	})

	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	reader := openJournal(t, ctx, srv.URL+"/dns/journal", "")
	events := readEvents(t, reader, 4)
	var added, subnet, removed types.DNSJournalEntryRes
	if err := json.Unmarshal([]byte(events[1].data), &added); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(events[2].data), &subnet); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(events[3].data), &removed); err != nil {
		t.Fatal(err)
	}
	if len(added.Matches) != 1 || added.Matches[0].ID != "0c0c0c0c" || added.Matches[0].Kind != "group" {
		t.Errorf("rule added after the query: matches = %+v", added.Matches)
	}
	if len(subnet.Matches) != 1 || subnet.Matches[0].ID != "2410cbbd" || subnet.Matches[0].RuleType != "subnet" || subnet.Matches[0].Domain != "155.133.230.5" {
		t.Errorf("subnet rule added after the query: matches = %+v", subnet.Matches)
	}
	if len(removed.Matches) != 0 {
		t.Errorf("rule removed after the query: matches = %+v", removed.Matches)
	}

	// The journal itself keeps what happened at query time.
	if _, _, stored := journal.Read(&dnsJournal.Cursor{}); len(stored) != 3 || len(stored[0].Matches) != 0 || len(stored[1].Matches) != 0 || len(stored[2].Matches) != 1 {
		t.Errorf("rematching changed the journal: %+v", stored)
	}

	// Live entries keep the matches made at query time.
	journal.Add(epoch, dnsJournal.Entry{
		Name:    "live.example",
		Names:   []string{"live.example"},
		Matches: []dnsJournal.Match{{ID: "1a2b3c4e"}},
	})
	live := readEvents(t, reader, 1)
	if !strings.Contains(live[0].data, "1a2b3c4e") {
		t.Errorf("live entry = %s", live[0].data)
	}
}

// Чтение всего буфера при подключении требует нескольких порций даже без
// новых ответов и сигналов. Сопоставить заново нужно каждую порцию.
func TestDNSJournalBatchedReplay(t *testing.T) {
	journal := dnsJournal.New(1)
	epoch := journal.SetRecording(true).Epoch
	const n = 81
	for range n {
		journal.Add(epoch, dnsJournal.Entry{Name: "rematched.example", Names: []string{"rematched.example"}})
	}
	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reader := openJournal(t, ctx, srv.URL+"/dns/journal", "")
	h := hello(t, readEvents(t, reader, 1)[0])
	if h.Count != n || h.Dropped != 0 || h.MemoryUsed <= 0 {
		t.Fatalf("invalid snapshot stats: %+v", h)
	}
	for i, e := range readEvents(t, reader, n) {
		var row types.DNSJournalEntryRes
		if e.event != "entry" || json.Unmarshal([]byte(e.data), &row) != nil || len(row.Matches) != 1 ||
			row.ID != row.RetainedFrom+uint64(i) || row.RetainedFrom == 0 || row.MemoryUsed != h.MemoryUsed {
			t.Fatalf("row %d: %+v", i, e)
		}
	}
	journal.Add(epoch, dnsJournal.Entry{Name: "live.example", Names: []string{"rematched.example"}})
	live := readEvents(t, reader, 1)[0]
	if live.event != "entry" || !strings.Contains(live.data, "live.example") || strings.Contains(live.data, "0c0c0c0c") {
		t.Fatalf("live entry was rematched: %+v", live)
	}
}

func TestDNSJournalDroppedStatus(t *testing.T) {
	journal := dnsJournal.New(1)
	epoch := journal.SetRecording(true).Epoch
	router := NewRouter(journalApp{journal: journal})
	srv := httptest.NewServer(router)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reader := openJournal(t, ctx, srv.URL+"/dns/journal", "")
	hello(t, readEvents(t, reader, 1)[0])
	journal.Add(epoch, dnsJournal.Entry{Name: strings.Repeat("x", dnsJournal.MemoryLimit+1)})
	event := readEvents(t, reader, 1)[0]
	var status types.DNSCaptureRes
	if event.event != "capture" || json.Unmarshal([]byte(event.data), &status) != nil || status.Dropped != 1 ||
		status.Count != 0 || !status.Enabled || status != captureCommand(t, router, "GET", "") {
		t.Fatalf("capture after oversize entry: %+v", event)
	}
	checkCapture(t, event.data, status)
	captureCommand(t, router, "DELETE", "")
	if h := hello(t, readEvents(t, reader, 1)[0]); !h.Enabled || h.Resumed || h.Dropped != 0 {
		t.Fatalf("dropped counter survived clear: %+v", h)
	}
}

func TestDNSJournalReplayAfterEviction(t *testing.T) {
	journal := dnsJournal.New(1)
	epoch := journal.SetRecording(true).Epoch
	journal.Add(epoch, dnsJournal.Entry{Name: "evicted.example"})
	cursor := fmt.Sprintf("%s:%d", epoch, journal.Stats().Through)
	// Вытесняем и саму запись, и следующую за ней. В курсоре остаётся
	// правильная эпоха, но продолжить поток без разрыва уже невозможно.
	entry := dnsJournal.Entry{Name: "retained.example", Answers: []dnsJournal.Answer{{Value: strings.Repeat("x", 1024)}}}
	for range 1100 {
		journal.Add(epoch, entry)
	}
	stats := journal.Stats()
	if stats.RetainedFrom <= 2 || stats.Dropped != 0 || stats.Count < 1 {
		t.Fatalf("expected normal eviction: %+v", stats)
	}
	srv := httptest.NewServer(NewRouter(journalApp{journal: journal}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reader := openJournal(t, ctx, srv.URL+"/dns/journal", cursor)
	events := readEvents(t, reader, 2)
	h := hello(t, events[0])
	var row types.DNSJournalEntryRes
	if h.Resumed || h.Count != stats.Count || json.Unmarshal([]byte(events[1].data), &row) != nil ||
		row.ID != stats.RetainedFrom || row.RetainedFrom != row.ID {
		t.Fatalf("old cursor must replay from the oldest retained row: %+v %+v", h, row)
	}
}
