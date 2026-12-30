package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type journalCapture struct {
	Enabled     bool   `json:"enabled"`
	Capacity    int    `json:"capacity"`
	Count       int    `json:"count"`
	MemoryLimit int    `json:"memory_limit"`
	MemoryUsed  int    `json:"memory_used"`
	Dropped     uint64 `json:"dropped"`
}

func (state journalCapture) check(t testing.TB) {
	t.Helper()
	if state.MemoryLimit != 1<<20 || state.Capacity < 1 || state.Count < 0 || state.Count > state.Capacity {
		t.Fatalf("invalid DNS history limits: %+v", state)
	}
	if state.Enabled {
		if state.MemoryUsed != state.MemoryLimit {
			t.Fatalf("recording must allocate the 1 MiB buffer: %+v", state)
		}
	} else if state.MemoryUsed <= 0 || state.MemoryUsed >= state.MemoryLimit || state.Count != 0 {
		t.Fatalf("stopped journal retained its history: %+v", state)
	}
}

func setJournalCapture(t testing.TB, enabled bool) {
	t.Helper()
	var state journalCapture
	api.OK(t, "PUT", "/system/dns/capture", map[string]bool{"enabled": enabled}, &state)
	state.check(t)
	if state.Enabled != enabled {
		t.Fatalf("capture = %+v, want enabled=%v", state, enabled)
	}
}

type journalHello struct {
	journalCapture
	Size    int  `json:"size"`
	Resumed bool `json:"resumed"`
}

type journalMatch struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	RuleID   string `json:"ruleId"`
	RuleType string `json:"ruleType"`
	Rule     string `json:"rule"`
	Domain   string `json:"domain"`
}

type journalEntry struct {
	ID           uint64 `json:"id"`
	RetainedFrom uint64 `json:"retained_from"`
	Time         int64  `json:"time"`
	Client       string `json:"client"`
	Network      string `json:"network"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	Rcode        string `json:"rcode"`
	Answers      []struct {
		Name  string `json:"name"`
		Type  string `json:"type"`
		Value string `json:"value"`
		TTL   uint32 `json:"ttl"`
	} `json:"answers"`
	DroppedAAAA bool           `json:"droppedAAAA"`
	Matches     []journalMatch `json:"matches"`

	eventID string
}

// journalStream reads GET /dns/journal in the background, the way the WebUI does.
type journalStream struct {
	Hello   journalHello
	hellos  chan journalHello
	entries chan journalEntry
	cancel  context.CancelFunc
	done    chan struct{}
}

// openJournal connects to the journal stream; lastEventID resumes a previous stream.
func openJournal(t testing.TB, token, lastEventID string) *journalStream {
	t.Helper()
	s, code := tryOpenJournal(t, token, lastEventID)
	if s == nil {
		t.Fatalf("GET /dns/journal = %d", code)
	}
	return s
}

func tryOpenJournal(t testing.TB, token, lastEventID string) (*journalStream, int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, mtBase+"/dns/journal", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET /dns/journal: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, resp.StatusCode
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}

	s := &journalStream{
		hellos: make(chan journalHello, 8), entries: make(chan journalEntry, 4096),
		cancel: cancel, done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		defer close(s.entries)
		defer close(s.hellos)
		defer resp.Body.Close()
		reader := bufio.NewReader(resp.Body)
		var id, event, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				switch event {
				case "hello":
					var hello journalHello
					if err := json.Unmarshal([]byte(data), &hello); err != nil {
						t.Errorf("bad hello %q: %v", data, err)
						return
					}
					select {
					case s.hellos <- hello:
					case <-ctx.Done():
						return
					}
				case "entry":
					var e journalEntry
					if err := json.Unmarshal([]byte(data), &e); err != nil {
						t.Errorf("bad entry %q: %v", data, err)
					}
					e.eventID = id
					select {
					case s.entries <- e:
					case <-ctx.Done():
						return
					}
				}
				id, event, data = "", "", ""
			case strings.HasPrefix(line, "id: "):
				id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	t.Cleanup(s.Close)

	s.Hello = s.nextHello(t)
	return s, http.StatusOK
}

func (s *journalStream) nextHello(t testing.TB) journalHello {
	t.Helper()
	select {
	case hello, ok := <-s.hellos:
		if !ok {
			t.Fatal("journal stream closed before hello")
		}
		hello.check(t)
		if hello.Size != hello.Capacity {
			t.Fatalf("SSE size disagrees with the buffer capacity: %+v", hello)
		}
		return hello
	case <-time.After(10 * time.Second):
		t.Fatal("no hello event from the journal")
		return journalHello{}
	}
}

func (s *journalStream) Close() {
	s.cancel()
	<-s.done
}

// Wait returns the first entry for name (skipping others) or fails after timeout.
func (s *journalStream) Wait(t testing.TB, name, qtype string, timeout time.Duration) journalEntry {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case e, ok := <-s.entries:
			if !ok {
				t.Fatalf("journal stream closed while waiting for %s %s", name, qtype)
			}
			if e.Name == name && e.Type == qtype {
				return e
			}
		case <-deadline:
			t.Fatalf("no journal entry for %s %s within %v", name, qtype, timeout)
		}
	}
}

// Names drains what arrives within d and returns the names of the entries.
func (s *journalStream) Names(d time.Duration) []string {
	var names []string
	deadline := time.After(d)
	for {
		select {
		case e, ok := <-s.entries:
			if !ok {
				return names
			}
			names = append(names, e.Name)
		case <-deadline:
			return names
		}
	}
}

func ruleID(t testing.TB, g Group, pattern string) string {
	t.Helper()
	if g.Rules != nil {
		for _, r := range *g.Rules {
			if r.Rule == pattern {
				return r.ID
			}
		}
	}
	t.Fatalf("group %s has no rule %q", g.ID, pattern)
	return ""
}

// The journal shows the answer the client got and every rule set it matched, in the order they apply: a
// subscription first, then the groups in their order. The last one is where the traffic goes.
func TestJournalShowsWhereTheQueryWent(t *testing.T) {
	StartDaemonRaw(t, DaemonConfig{ShowAll: true, Subscriptions: `  - id: 5ab5c000
    name: list
    interface: ` + wan + `
    enable: true
    url: http://127.0.0.1:1/never-fetched
    interval: 0
    rules:
      - id: 5ab5c001
        rule: cdn.journal.test
        type: namespace
        enable: true
`}.YAML())
	setJournalCapture(t, true)
	first := api.CreateGroup(t, Group{Name: "broad", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "namespace", Rule: "journal.test", Enable: true}}})
	second := api.CreateGroup(t, Group{Name: "google", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "wildcard", Rule: "*google.journal.test", Enable: true}}})
	SetZone(t,
		ZoneRecord{Name: "notagoogle.journal.test", Type: "CNAME", Value: "edge.cdn.journal.test"},
		ZoneRecord{Name: "edge.cdn.journal.test", Type: "A", Value: "203.0.113.140"},
	)

	stream := openJournal(t, "", "")
	if !stream.Hello.Enabled || stream.Hello.Resumed {
		t.Fatalf("hello = %+v, want a fresh active stream", stream.Hello)
	}
	query(t, "notagoogle.journal.test", "A")
	e := stream.Wait(t, "notagoogle.journal.test", "A", 10*time.Second)

	if e.Rcode != "NOERROR" || e.Network != "udp" || !strings.HasPrefix(e.Client, "192.168.1.") {
		t.Errorf("entry = %+v", e)
	}
	if len(e.Answers) != 2 || e.Answers[0].Type != "CNAME" || e.Answers[0].Value != "edge.cdn.journal.test" ||
		e.Answers[1].Type != "A" || e.Answers[1].Value != "203.0.113.140" {
		t.Errorf("answers = %+v", e.Answers)
	}

	// Groups apply in the order the API lists them; the later one wins.
	order := api.Groups(t, false)
	broad, google := first, second
	if len(order) == 2 && order[0].ID == second.ID {
		broad, google = second, first
	}
	groupMatch := func(g Group) journalMatch {
		rule := (*g.Rules)[0]
		return journalMatch{Kind: "group", ID: g.ID, Name: g.Name, RuleID: ruleID(t, g, rule.Rule),
			RuleType: rule.Type, Rule: rule.Rule, Domain: "notagoogle.journal.test"}
	}
	want := []journalMatch{
		{Kind: "subscription", ID: "5ab5c000", Name: "list", RuleID: "5ab5c001", RuleType: "namespace",
			Rule: "cdn.journal.test", Domain: "edge.cdn.journal.test"},
		groupMatch(broad),
		groupMatch(google),
	}
	if len(e.Matches) != len(want) {
		t.Fatalf("matches = %+v, want %+v", e.Matches, want)
	}
	for i := range want {
		if e.Matches[i] != want[i] {
			t.Errorf("match %d = %+v, want %+v", i, e.Matches[i], want[i])
		}
	}
	// The journal must agree with the routing: the winner's ipset holds the address.
	waitMembers(t, ipsetName(google.ID, false), "203.0.113.140")
}

// Recording requires an explicit start and keeps running when every viewer disconnects.
func TestJournalKeepsHistoryAndResumes(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true})
	SetZone(t,
		ZoneRecord{Name: "before.journal.test", Type: "A", Value: "203.0.113.141"},
		ZoneRecord{Name: "missed.journal.test", Type: "A", Value: "203.0.113.142"},
		ZoneRecord{Name: "live.journal.test", Type: "A", Value: "203.0.113.143"},
	)
	var state journalCapture
	api.OK(t, "GET", "/system/dns/capture", nil, &state)
	state.check(t)
	if state.Enabled || state.Dropped != 0 {
		t.Fatalf("initial capture = %+v", state)
	}
	first := openJournal(t, "", "")
	if first.Hello.Enabled {
		t.Fatal("opening a viewer started recording")
	}
	query(t, "before.journal.test", "A")
	api.OK(t, "GET", "/system/dns/capture", nil, &state)
	if state.Enabled {
		t.Fatal("read-only requests started recording")
	}
	if names := first.Names(time.Second); len(names) != 0 {
		t.Fatalf("recorded queries before start: %v", names)
	}
	setJournalCapture(t, true)
	if hello := first.nextHello(t); !hello.Enabled || hello.Resumed {
		t.Fatalf("start did not reset the viewer: %+v", hello)
	}
	query(t, "live.journal.test", "A")
	e := first.Wait(t, "live.journal.test", "A", 10*time.Second)
	if len(e.Matches) != 0 {
		t.Errorf("a name without rules matched %+v", e.Matches)
	}
	lastID := e.eventID
	first.Close()

	// No subscribers are connected while this query is processed.
	query(t, "missed.journal.test", "A")
	resumed := openJournal(t, "", lastID)
	if !resumed.Hello.Resumed {
		t.Fatal("a known Last-Event-ID must resume the stream")
	}
	if names := resumed.Names(2 * time.Second); len(names) != 1 || names[0] != "missed.journal.test" {
		t.Fatalf("resumed stream replayed %v, want only missed.journal.test", names)
	}

	// After a daemon restart the old IDs mean nothing: the client starts over.
	Restart(t)
	again := openJournal(t, "", lastID)
	if again.Hello.Resumed || again.Hello.Enabled {
		t.Fatalf("daemon restart must forget the previous session: %+v", again.Hello)
	}
}

func TestJournalClearAndStopResetEveryViewer(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	SetZone(t,
		ZoneRecord{Name: "before.journal.test", Type: "A", Value: "203.0.113.141"},
		ZoneRecord{Name: "after.journal.test", Type: "A", Value: "203.0.113.142"},
	)
	setJournalCapture(t, true)
	viewers := []*journalStream{openJournal(t, "", ""), openJournal(t, "", "")}
	checkReset := func(enabled bool, lastID string) {
		t.Helper()
		for _, viewer := range viewers {
			if hello := viewer.nextHello(t); hello.Resumed || hello.Enabled != enabled {
				t.Fatalf("viewer was not reset to enabled=%v: %+v", enabled, hello)
			}
		}
		reconnected := openJournal(t, "", lastID)
		defer reconnected.Close()
		if reconnected.Hello.Resumed || reconnected.Hello.Enabled != enabled {
			t.Fatalf("stale cursor accepted after reset: %+v", reconnected.Hello)
		}
		if names := reconnected.Names(time.Second); len(names) != 0 {
			t.Fatalf("history after reset: %v", names)
		}
	}
	queryAndRead := func(name string) string {
		t.Helper()
		query(t, name, "A")
		first := viewers[0].Wait(t, name, "A", 10*time.Second)
		second := viewers[1].Wait(t, name, "A", 10*time.Second)
		if first.eventID == "" || first.eventID != second.eventID {
			t.Fatalf("viewers received different cursors: %q, %q", first.eventID, second.eventID)
		}
		return first.eventID
	}

	lastID := queryAndRead("before.journal.test")
	var cleared struct {
		journalCapture
		Cleared bool `json:"cleared"`
	}
	api.OK(t, "DELETE", "/system/dns/queries", nil, &cleared)
	cleared.check(t)
	if !cleared.Cleared || !cleared.Enabled || cleared.Count != 0 || cleared.Capacity != viewers[0].Hello.Size {
		t.Fatalf("clearing history must leave recording active: %+v", cleared)
	}
	checkReset(true, lastID)
	lastID = queryAndRead("after.journal.test")
	setJournalCapture(t, false)
	checkReset(false, lastID)
	query(t, "before.journal.test", "A")
	for _, viewer := range viewers {
		if names := viewer.Names(time.Second); len(names) != 0 {
			t.Fatalf("queries recorded after stop: %v", names)
		}
	}
}

// Several journal pages work at once, a page that stops reading slows neither DNS nor the others, and the
// number of streams is capped instead of exhausting the router.
func TestJournalManySubscribers(t *testing.T) {
	d := UseDaemon(t, DaemonConfig{ShowAll: true})
	setJournalCapture(t, true)
	const n = 40
	var zone []ZoneRecord
	for i := 1; i <= n; i++ {
		zone = append(zone, ZoneRecord{Name: fmt.Sprintf("h%d.many.journal.test", i), Type: "A", Value: fmt.Sprintf("203.0.115.%d", i)})
	}
	SetZone(t, zone...)

	// A client that sends the request and never reads the response.
	stuck, err := net.Dial("tcp", strings.TrimPrefix(strings.TrimSuffix(mtBase, "/api/v1"), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	fmt.Fprint(stuck, "GET /api/v1/dns/journal HTTP/1.1\r\nHost: router\r\n\r\n")

	readers := []*journalStream{openJournal(t, "", ""), openJournal(t, "", ""), openJournal(t, "", "")}
	readers[2].Close() // a tab closed mid-way

	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := 1; i <= n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := exchange("udp", fmt.Sprintf("h%d.many.journal.test", i), "A"); err != nil {
				t.Errorf("query %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()

	for i, r := range readers[:2] {
		seen := map[string]bool{}
		deadline := time.Now().Add(15 * time.Second)
		for len(seen) < n && time.Now().Before(deadline) {
			for _, name := range r.Names(500 * time.Millisecond) {
				if strings.HasSuffix(name, ".many.journal.test") {
					seen[name] = true
				}
			}
		}
		if len(seen) != n {
			t.Errorf("reader %d saw %d of %d queries", i, len(seen), n)
		}
	}

	// One stuck client and two active readers already occupy three of the eight slots.
	var extra []*journalStream
	for len(extra)+3 < 8 {
		s, code := tryOpenJournal(t, "", "")
		if s == nil {
			t.Fatalf("stream %d refused with %d before the limit", len(extra)+4, code)
		}
		extra = append(extra, s)
	}
	if s, code := tryOpenJournal(t, "", ""); s != nil || code != http.StatusTooManyRequests {
		t.Fatalf("stream over the limit: %d, want 429", code)
	}
	// Closed streams free their slots.
	extra[0].Close()
	WaitFor(t, 5*time.Second, "a free journal slot", func() bool {
		s, _ := tryOpenJournal(t, "", "")
		if s != nil {
			s.Close()
		}
		return s != nil
	})

	if d.Exited() {
		t.Fatal("daemon died")
	}
}

// The journal includes answers unrelated to routing and replies generated by the proxy.
func TestJournalRecordsAllQuestions(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	setJournalCapture(t, true)
	SetZone(t,
		ZoneRecord{Name: "gone.journal.test", Type: "NXDOMAIN"},
		ZoneRecord{Name: "v6.journal.test", Type: "AAAA", Value: "2001:db8::144"},
	)
	stream := openJournal(t, "", "")

	for _, q := range []struct {
		name, qtype, rcode string
		droppedAAAA        bool
	}{
		{"gone.journal.test", "A", "NXDOMAIN", false},
		{"v6.journal.test", "AAAA", "NOERROR", true},
		{"txt.journal.test", "TXT", "NOERROR", false},
		// The proxy answers PTR locally, whereas the upstream would return NOERROR.
		{"9.113.0.203.in-addr.arpa", "PTR", "NXDOMAIN", false},
	} {
		if got := queryRcode(t, q.name, q.qtype); got != q.rcode {
			t.Fatalf("%s %s returned %s, want %s", q.name, q.qtype, got, q.rcode)
		}
		e := stream.Wait(t, q.name, q.qtype, 10*time.Second)
		if e.Rcode != q.rcode || e.DroppedAAAA != q.droppedAAAA || len(e.Answers) != 0 {
			t.Errorf("entry = %+v, want %s, droppedAAAA=%v and no answers", e, q.rcode, q.droppedAAAA)
		}
	}
}

func TestJournalIgnoresLegacySize(t *testing.T) {
	for _, size := range []int{0, 2} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			cfg := DaemonConfig{ShowAll: true}.YAML()
			legacy := fmt.Sprintf("app:\n  dnsJournal:\n    size: %d\n", size)
			StartDaemonRaw(t, strings.Replace(cfg, "app:\n", legacy, 1))
			setJournalCapture(t, true)
			SetZone(t, ZoneRecord{Name: "legacy.journal.test", Type: "A", Value: "203.0.113.145"})
			for range 3 {
				query(t, "legacy.journal.test", "A")
			}
			stream := openJournal(t, "", "")
			if stream.Hello.Count < 3 {
				t.Fatalf("legacy size=%d affected recording: %+v", size, stream.Hello)
			}
			api.Save(t)
			if strings.Contains(rt.MustRun(t, "cat "+configPath), "dnsJournal:") {
				t.Fatal("saving config restored the obsolete journal setting")
			}
		})
	}
}

// Large answers fill the byte budget well before the maximum number of rows.
func TestJournalEvictsOldestWithinMemoryLimit(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	setJournalCapture(t, true)
	name := strings.Repeat(strings.Repeat("a", 60)+".", 3) + "bulk.journal.test"
	var zone []ZoneRecord
	// Fill the ring before the upstream DNS server closes its TCP connection after 128 replies.
	for i := 1; i <= 64; i++ {
		zone = append(zone, ZoneRecord{Name: name, Type: "A", Value: fmt.Sprintf("203.0.113.%d", i)})
	}
	SetZone(t, zone...)
	stream := openJournal(t, "", "")
	var first, last journalEntry
	// The owner names in these answers alone exceed the byte budget.
	maxQueries := stream.Hello.MemoryLimit/(len(name)*len(zone)) + 1
	// Fill the journal on one DNS connection instead of forwarding a new
	// TCP handshake through the emulator for each identical question.
	client := dns.Client{Net: "tcp", Timeout: 10 * time.Second}
	conn, err := client.Dial("127.0.0.1:8053")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for i := range maxQueries {
		m := new(dns.Msg).SetQuestion(dns.Fqdn(name), dns.TypeA)
		r, _, err := client.ExchangeWithConn(m, conn)
		if err != nil {
			t.Fatalf("query %d: %v", i+1, err)
		}
		if len(answers(r)) != len(zone) {
			t.Fatalf("incomplete DNS answer to query %d", i+1)
		}
		last = stream.Wait(t, name, "A", 10*time.Second)
		if i == 0 {
			first = last
		}
		if last.RetainedFrom > first.ID {
			break
		}
	}

	var state journalCapture
	api.OK(t, "GET", "/system/dns/capture", nil, &state)
	state.check(t)
	if last.RetainedFrom <= first.ID || last.RetainedFrom > last.ID ||
		state.Count != int(last.ID-last.RetainedFrom+1) || state.Count >= state.Capacity || state.Dropped != 0 {
		t.Fatalf("retained IDs %d..%d after starting at %d, state = %+v", last.RetainedFrom, last.ID, first.ID, state)
	}
	replay := openJournal(t, "", "")
	oldest := replay.Wait(t, name, "A", 10*time.Second)
	if replay.Hello.Count != state.Count || oldest.ID != last.RetainedFrom {
		t.Fatalf("replay from %d with %d rows, want from %d with %d", oldest.ID, replay.Hello.Count, last.RetainedFrom, state.Count)
	}
}

func TestJournalRequiresAuth(t *testing.T) {
	StartDaemonRaw(t, authedConfig())
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/system/dns/capture", nil},
		{"PUT", "/system/dns/capture", map[string]bool{"enabled": true}},
		{"DELETE", "/system/dns/queries", nil},
	} {
		if code := api.Status(t, request.method, request.path, request.body); code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token = %d, want 401", request.method, request.path, code)
		}
	}
	if s, code := tryOpenJournal(t, "", ""); s != nil || code != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", code)
	}
	code, body := rawDo(t, "POST", "/auth", "", map[string]string{"login": sshUser, "password": sshPass})
	if code != http.StatusOK {
		t.Fatalf("login = %d %s", code, body)
	}
	var tok struct{ Token string }
	if err := json.Unmarshal(body, &tok); err != nil || tok.Token == "" {
		t.Fatalf("token: %s", body)
	}
	if code, data := rawDo(t, "PUT", "/system/dns/capture", tok.Token, map[string]bool{"enabled": true}); code != http.StatusOK {
		t.Fatalf("start with token = %d %s", code, data)
	}
	if !openJournal(t, tok.Token, "").Hello.Enabled {
		t.Fatal("authorized start did not enable recording")
	}
}

// In NFQUEUE mode the journal is fed from the queue: answers of the router's own DNS to LAN clients.
func TestNFQueueJournal(t *testing.T) {
	requireNFQueue(t)
	routerDNSFromZone(t)
	StartDaemon(t, DaemonConfig{Mode: "nfqueue", ShowAll: true})
	setJournalCapture(t, true)
	SetZone(t, ZoneRecord{Name: "nfq.journal.test", Type: "A", Value: "203.0.113.160"})
	stream := openJournal(t, "", "")
	query(t, "nfq.journal.test", "A")
	if e := stream.Wait(t, "nfq.journal.test", "A", 10*time.Second); len(e.Answers) != 1 || e.Answers[0].Value != "203.0.113.160" {
		t.Errorf("entry = %+v", e)
	}
}

// A new connection matches the buffered answers against the current rules: the history follows rules added
// and deleted after the queries, while the journal itself keeps nothing of it between connections.
func TestJournalRematchesHistoryOnConnect(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	setJournalCapture(t, true)
	name := "p2p-fra1.discovery.steamserver.net"
	SetZone(t, ZoneRecord{Name: name, Type: "A", Value: "203.0.113.170"})
	keeper := openJournal(t, "", "")
	query(t, name, "A")
	if e := keeper.Wait(t, name, "A", 10*time.Second); len(e.Matches) != 0 {
		t.Fatalf("matched before any rule: %+v", e.Matches)
	}

	g := api.CreateGroup(t, Group{Name: "games", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "namespace", Rule: "steamserver.net", Enable: true}}})
	e := openJournal(t, "", "").Wait(t, name, "A", 10*time.Second)
	if len(e.Matches) != 1 || e.Matches[0].ID != g.ID || e.Matches[0].Rule != "steamserver.net" {
		t.Fatalf("after adding the rule: matches = %+v", e.Matches)
	}

	api.OK(t, "DELETE", "/groups/"+g.ID+"/rules/"+ruleID(t, g, "steamserver.net"), nil, nil)
	if e := openJournal(t, "", "").Wait(t, name, "A", 10*time.Second); len(e.Matches) != 0 {
		t.Fatalf("after deleting the rule: matches = %+v", e.Matches)
	}
}

// The journal follows subscriptions the same way it follows groups: a rule a sync brought in shows up, its ID
// survives later syncs (so the WebUI can still jump to it), a group overrides it, and a rule that left the list
// or a disabled subscription disappears from the history on the next connection.
func TestJournalFollowsSubscriptions(t *testing.T) {
	UseDaemon(t, DaemonConfig{ShowAll: true})
	setJournalCapture(t, true)
	name := "cdn.steamcontent.journal.test"
	SetZone(t, ZoneRecord{Name: name, Type: "A", Value: "203.0.113.180"})
	matchesNow := func() []journalMatch {
		t.Helper()
		return openJournal(t, "", "").Wait(t, name, "A", 10*time.Second).Matches
	}

	url := publishList(t, "journal.txt", "unrelated.example\n")
	sub := createSub(t, Subscription{Name: "steam", Interface: wan, Enable: ptr(true), URL: url})
	api.OK(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil, nil)
	keeper := openJournal(t, "", "")
	query(t, name, "A")
	if e := keeper.Wait(t, name, "A", 10*time.Second); len(e.Matches) != 0 {
		t.Fatalf("matched before the list had the rule: %+v", e.Matches)
	}

	// The list gains the rule: the old query now shows the subscription.
	publishList(t, "journal.txt", "unrelated.example\nsteamcontent.journal.test\n")
	var synced struct{ Rules []SubRule }
	api.OK(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil, &synced)
	var steamRule SubRule
	for _, r := range synced.Rules {
		if r.Rule == "steamcontent.journal.test" {
			steamRule = r
		}
	}
	m := matchesNow()
	if len(m) != 1 || m[0].Kind != "subscription" || m[0].ID != sub.ID || m[0].RuleID != steamRule.ID {
		t.Fatalf("after the sync added the rule: %+v (rule %+v)", m, steamRule)
	}

	// Another sync with the rule still in the list keeps its ID: the link from the journal stays valid.
	publishList(t, "journal.txt", "steamcontent.journal.test\nanother.example\n")
	api.OK(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil, nil)
	if m := matchesNow(); len(m) != 1 || m[0].RuleID != steamRule.ID {
		t.Fatalf("rule ID changed on resync: %+v, was %s", m, steamRule.ID)
	}

	// A group applies after subscriptions and wins; the subscription stays listed as overridden.
	g := api.CreateGroup(t, Group{Name: "mine", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "domain", Rule: name, Enable: true}}})
	if m := matchesNow(); len(m) != 2 || m[0].Kind != "subscription" || m[1].ID != g.ID {
		t.Fatalf("subscription and group: %+v, want the subscription first and the group last", m)
	}
	api.OK(t, "DELETE", "/groups/"+g.ID, nil, nil)

	// Disabled subscription: nothing routes the name any more.
	cur := api.Subscriptions(t)[0]
	cur.Enable = ptr(false)
	api.OK(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{cur}}, nil)
	if m := matchesNow(); len(m) != 0 {
		t.Fatalf("disabled subscription still matched: %+v", m)
	}
	cur.Enable = ptr(true)
	api.OK(t, "PUT", "/subscriptions", map[string]any{"subscriptions": []Subscription{cur}}, nil)

	// The rule leaves the list.
	publishList(t, "journal.txt", "another.example\n")
	api.OK(t, "POST", "/subscriptions/"+sub.ID+"/sync", nil, nil)
	if m := matchesNow(); len(m) != 0 {
		t.Fatalf("rule removed from the list still matched: %+v", m)
	}
}

// Subnet rules (IPv4 and IPv6) show up in the journal for answers whose IPs fall into them, override earlier
// domain rules in apply order, and participate in history rematching on reconnect.
func TestJournalShowsSubnetMatches(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true, DisableAAAA: true})
	setJournalCapture(t, true)
	v4Name := "cache1-waw2.subnet.journal.test"
	v6Name := "v6.subnet.journal.test"
	SetZone(t,
		ZoneRecord{Name: v4Name, Type: "A", Value: "155.133.230.5"},
		ZoneRecord{Name: v6Name, Type: "AAAA", Value: "2001:db8::5"},
	)

	// Record a query before any rules exist, then add domain + subnet groups.
	keeper := openJournal(t, "", "")
	query(t, v4Name, "A")
	if e := keeper.Wait(t, v4Name, "A", 10*time.Second); len(e.Matches) != 0 {
		t.Fatalf("matched before any rule: %+v", e.Matches)
	}

	domainGroup := api.CreateGroup(t, Group{Name: "domain-first", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "namespace", Rule: "subnet.journal.test", Enable: true}}})
	subnetGroup := api.CreateGroup(t, Group{Name: "steam-net", Interface: wan, Enable: ptr(true), Rules: &[]Rule{
		{Type: "subnet", Rule: "155.133.224.0/19", Enable: true},
		{Type: "subnet6", Rule: "2001:db8::/32", Enable: true},
	}})

	// History rematch picks up both the domain group and the later subnet group.
	replayed := openJournal(t, "", "").Wait(t, v4Name, "A", 10*time.Second)
	wantV4 := []journalMatch{
		{Kind: "group", ID: domainGroup.ID, Name: domainGroup.Name, RuleID: ruleID(t, domainGroup, "subnet.journal.test"),
			RuleType: "namespace", Rule: "subnet.journal.test", Domain: v4Name},
		{Kind: "group", ID: subnetGroup.ID, Name: subnetGroup.Name, RuleID: ruleID(t, subnetGroup, "155.133.224.0/19"),
			RuleType: "subnet", Rule: "155.133.224.0/19", Domain: "155.133.230.5"},
	}
	if len(replayed.Matches) != len(wantV4) || replayed.Matches[0] != wantV4[0] || replayed.Matches[1] != wantV4[1] {
		t.Fatalf("replayed v4 matches = %+v, want %+v", replayed.Matches, wantV4)
	}

	// Live queries match IPv4 subnet and IPv6 subnet6.
	stream := openJournal(t, "", "")
	query(t, v4Name, "A")
	liveV4 := stream.Wait(t, v4Name, "A", 10*time.Second)
	if len(liveV4.Matches) != len(wantV4) || liveV4.Matches[0] != wantV4[0] || liveV4.Matches[1] != wantV4[1] {
		t.Fatalf("live v4 matches = %+v, want %+v", liveV4.Matches, wantV4)
	}

	query(t, v6Name, "AAAA")
	liveV6 := stream.Wait(t, v6Name, "AAAA", 10*time.Second)
	wantV6 := journalMatch{
		Kind: "group", ID: subnetGroup.ID, Name: subnetGroup.Name, RuleID: ruleID(t, subnetGroup, "2001:db8::/32"),
		RuleType: "subnet6", Rule: "2001:db8::/32", Domain: "2001:db8::5",
	}
	if len(liveV6.Matches) != 2 || liveV6.Matches[1] != wantV6 {
		t.Fatalf("live v6 matches = %+v, want winner %+v", liveV6.Matches, wantV6)
	}

	// Removing the subnet rule removes it from history rematch.
	api.OK(t, "DELETE", "/groups/"+subnetGroup.ID+"/rules/"+ruleID(t, subnetGroup, "155.133.224.0/19"), nil, nil)
	after := openJournal(t, "", "").Wait(t, v4Name, "A", 10*time.Second)
	if len(after.Matches) != 1 || after.Matches[0] != wantV4[0] {
		t.Fatalf("after deleting subnet rule: matches = %+v, want only %+v", after.Matches, wantV4[0])
	}
}

// With FakeIP enabled the journal records the fake address returned to the client along with its group match,
// and malformed Last-Event-ID headers fall back cleanly to a fresh replay (resumed=false).
func TestJournalWithFakeIPAndInvalidCursor(t *testing.T) {
	StartDaemon(t, DaemonConfig{ShowAll: true, FakeIP: "{enabled: true, mode: routed}"})
	setJournalCapture(t, true)

	g := api.CreateGroup(t, Group{
		Name: "j-fake", Interface: wan, Enable: ptr(true),
		Rules: &[]Rule{{Type: "domain", Rule: "fake.journal.test", Enable: true}},
	})
	SetZone(t, ZoneRecord{Name: "fake.journal.test", Type: "A", Value: "203.0.113.222"})

	stream := openJournal(t, "", "not-a-valid-cursor")
	if stream.Hello.Resumed {
		t.Errorf("malformed Last-Event-ID must not resume: %+v", stream.Hello)
	}

	got := one(t, "fake.journal.test", "A")
	if !isFake(got) {
		t.Fatalf("expected fake IP, got %s", got)
	}
	entry := stream.Wait(t, "fake.journal.test", "A", 10*time.Second)
	if len(entry.Answers) != 1 || entry.Answers[0].Value != got {
		t.Errorf("journal FakeIP answers = %+v, want [%s]", entry.Answers, got)
	}
	if len(entry.Matches) != 1 || entry.Matches[0].ID != g.ID {
		t.Errorf("journal FakeIP matches = %+v, want group %s", entry.Matches, g.ID)
	}
}
