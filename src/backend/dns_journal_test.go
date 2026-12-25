package magitrickle

import (
	"net"
	"net/netip"
	"testing"

	"magitrickle/models"
	"magitrickle/routing"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/intID"
	"magitrickle/utils/recordsCache"

	"github.com/miekg/dns"
)

func cnameResponse() dns.Msg {
	var m dns.Msg
	m.SetQuestion("notagoogle.com.", dns.TypeA)
	m.Response = true
	m.Answer = []dns.RR{
		&dns.CNAME{Hdr: dns.RR_Header{Name: "notagoogle.com.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 30}, Target: "edge.cdn.net."},
		&dns.A{Hdr: dns.RR_Header{Name: "edge.cdn.net.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("203.0.113.7").To4()},
	}
	return m
}

func TestJournalRecordsWinningGroup(t *testing.T) {
	a := newRunningApp(t, &fakeRouter{})
	a.recordsCache = recordsCache.New()
	a.dnsJournal = dnsJournal.New(10, 0)
	_, unsubscribe, err := a.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	defaults := *a.cfg()
	a.config.Store(&defaults)

	err = a.ReplaceSubscriptions([]*models.Subscription{{
		ID: intID.ID{0xa}, Name: "List", Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority,
		Rules: []*models.SubscriptionRule{{ID: intID.ID{0xa, 1}, Type: models.RuleTypeNamespace, Rule: "cdn.net", Enable: true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	err = a.ReplaceGroups([]*models.Group{{
		ID: intID.ID{0x1a, 0x2b, 0x3c, 0x4e}, Name: "Google", Interface: "wg1", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{{ID: intID.ID{0xb, 1}, Type: models.RuleTypeWildcard, Rule: "*google.com", Enable: true}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := a.dnsResponseHook(nil, dns.Msg{}, cnameResponse(), "udp"); err != nil {
		t.Fatal(err)
	}

	entries := a.dnsJournal.Since(0)
	if len(entries) != 1 {
		t.Fatalf("journal has %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Name != "notagoogle.com" || e.Type != "A" || e.Rcode != "NOERROR" || len(e.Answers) != 2 {
		t.Fatalf("unexpected entry %+v", e)
	}
	if len(e.Matches) != 2 {
		t.Fatalf("matches = %+v, want subscription then group", e.Matches)
	}
	sub, group := e.Matches[0], e.Matches[1]
	if !sub.Subscription || sub.Domain != "edge.cdn.net" || sub.Rule != "cdn.net" {
		t.Errorf("overridden match = %+v", sub)
	}
	if group.Subscription || group.ID != "1a2b3c4e" || group.RuleID != "0b010000" || group.Rule != "*google.com" || group.Domain != "notagoogle.com" {
		t.Errorf("winning match = %+v", group)
	}
}

func TestPriorityChangesWinningRuleSet(t *testing.T) {
	a := newRunningApp(t, &fakeRouter{})
	sub := &models.Subscription{
		ID: intID.ID{1}, Interface: "wg0", Enable: true, Priority: models.DefaultSubscriptionPriority,
		Rules: []*models.SubscriptionRule{{ID: intID.ID{1, 1}, Type: models.RuleTypeNamespace, Rule: "example.com", Enable: true}},
	}
	group := &models.Group{
		ID: intID.ID{2}, Interface: "wg1", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{{ID: intID.ID{2, 1}, Type: models.RuleTypeDomain, Rule: "example.com", Enable: true}},
	}
	if err := a.ReplaceSubscriptions([]*models.Subscription{sub}); err != nil {
		t.Fatal(err)
	}
	if err := a.ReplaceGroups([]*models.Group{group}); err != nil {
		t.Fatal(err)
	}
	if m := a.MatchDNS([]string{"example.com"}, nil); len(m) != 2 || m[1].ID != group.ID.String() {
		t.Fatalf("matches = %+v, want the group last", m)
	}

	_, err := a.UpdateGroup(group.ID, func(current *models.Group) (*models.Group, error) {
		lowered := current.Clone()
		lowered.Priority = models.DefaultSubscriptionPriority - 1
		return lowered, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if m := a.MatchDNS([]string{"example.com"}, nil); len(m) != 2 || m[1].ID != sub.ID.String() {
		t.Fatalf("matches = %+v, want the subscription last", m)
	}
}

func TestJournalSkipsWhenNoSubscribers(t *testing.T) {
	a := newRunningApp(t, &fakeRouter{})
	a.recordsCache = recordsCache.New()
	a.dnsJournal = dnsJournal.New(10, 0)
	defaults := *a.cfg()
	a.config.Store(&defaults)

	if _, err := a.dnsResponseHook(nil, dns.Msg{}, cnameResponse(), "udp"); err != nil {
		t.Fatal(err)
	}
	if got := a.dnsJournal.Since(0); len(got) != 0 {
		t.Fatalf("journal recorded %d entries without subscribers, want 0", len(got))
	}
}

func TestJournalSkipsOtherQuestionTypes(t *testing.T) {
	a := &App{recordsCache: recordsCache.New(), dnsJournal: dnsJournal.New(10, 0)}
	_, unsubscribe, err := a.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	a.recordJournal(ptrResponse(), nil, "udp", false, dnsMatchCache{})
	var txt dns.Msg
	txt.SetQuestion("example.com.", dns.TypeTXT)
	a.recordJournal(txt, nil, "udp", false, dnsMatchCache{})
	if got := a.dnsJournal.Since(0); len(got) != 0 {
		t.Fatalf("journal recorded %d non-routing answers", len(got))
	}
}

func TestJournalMarksDroppedAAAA(t *testing.T) {
	a := &App{recordsCache: recordsCache.New(), dnsJournal: dnsJournal.New(10, 0)}
	_, unsubscribe, err := a.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if _, err := a.dnsResponseHook(nil, dns.Msg{}, aaaaResponse(), "udp"); err != nil {
		t.Fatal(err)
	}
	entries := a.dnsJournal.Since(0)
	if len(entries) != 1 || !entries[0].DroppedAAAA || len(entries[0].Answers) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestDNSResponseCaseInsensitiveRoutingAndJournal(t *testing.T) {
	a := newRunningApp(t, &fakeRouter{})
	a.recordsCache = recordsCache.New()
	a.dnsJournal = dnsJournal.New(10, 0)
	_, unsubscribe, err := a.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	defaults := *a.cfg()
	a.config.Store(&defaults)

	if err := a.ReplaceGroups([]*models.Group{{
		ID: intID.ID{1}, Name: "Yandex", Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{{ID: intID.ID{2}, Type: models.RuleTypeDomain, Rule: "ya.ru", Enable: true}},
	}}); err != nil {
		t.Fatal(err)
	}

	var resp dns.Msg
	resp.SetQuestion("Ya.Ru.", dns.TypeA)
	resp.Response = true
	resp.Answer = []dns.RR{
		&dns.CNAME{Hdr: dns.RR_Header{Name: "Ya.Ru.", Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 30}, Target: "Edge.CDN.Net."},
		&dns.A{Hdr: dns.RR_Header{Name: "edge.cdn.net.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("203.0.113.9").To4()},
	}

	reply, err := a.dnsResponseHook(nil, dns.Msg{}, resp, "udp")
	if err != nil {
		t.Fatal(err)
	}
	// Ответ клиенту должен сохранить исходный регистр (совместимость с DNS 0x20).
	if reply != nil && reply.Question[0].Name != "Ya.Ru." {
		t.Fatalf("reply question case mutated: got %q, want %q", reply.Question[0].Name, "Ya.Ru.")
	}
	if got := a.recordsCache.GetAddresses("ya.ru"); len(got) != 1 {
		t.Fatalf("recordsCache.GetAddresses(ya.ru) = %v, want 1 address", got)
	}
	entries := a.dnsJournal.Since(0)
	if len(entries) != 1 || entries[0].Name != "ya.ru" || len(entries[0].Matches) != 1 || entries[0].Matches[0].Rule != "ya.ru" {
		t.Fatalf("unexpected journal entries: %+v", entries)
	}
}

func TestJournalRecordsSubnetMatches(t *testing.T) {
	a := newRunningApp(t, &fakeRouter{})
	a.recordsCache = recordsCache.New()
	a.dnsJournal = dnsJournal.New(10, 0)
	_, unsubscribe, err := a.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	defaults := *a.cfg()
	defaults.DNSProxy.DisableDropAAAA = true
	a.config.Store(&defaults)

	err = a.ReplaceGroups([]*models.Group{{
		ID: intID.ID{0x24, 0x10, 0xcb, 0xbd}, Name: "Steam", Interface: "wg0", Enable: true, Priority: models.DefaultGroupPriority,
		Rules: []*models.Rule{
			{ID: intID.ID{0x11}, Type: models.RuleTypeSubnet, Rule: "155.133.224.0/19", Enable: true},
			{ID: intID.ID{0x12}, Type: models.RuleTypeSubnet6, Rule: "2001:db8::/32", Enable: true},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	var v4 dns.Msg
	v4.SetQuestion("cache1-waw2.steamcontent.com.", dns.TypeA)
	v4.Response = true
	v4.Answer = []dns.RR{
		&dns.A{Hdr: dns.RR_Header{Name: "cache1-waw2.steamcontent.com.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 9048}, A: net.ParseIP("155.133.230.5").To4()},
	}
	if _, err := a.dnsResponseHook(nil, dns.Msg{}, v4, "udp"); err != nil {
		t.Fatal(err)
	}

	var v6 dns.Msg
	v6.SetQuestion("v6.steamcontent.com.", dns.TypeAAAA)
	v6.Response = true
	v6.Answer = []dns.RR{
		&dns.AAAA{Hdr: dns.RR_Header{Name: "v6.steamcontent.com.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60}, AAAA: net.ParseIP("2001:db8::5")},
	}
	if _, err := a.dnsResponseHook(nil, dns.Msg{}, v6, "udp"); err != nil {
		t.Fatal(err)
	}

	entries := a.dnsJournal.Since(0)
	if len(entries) != 2 {
		t.Fatalf("journal has %d entries, want 2", len(entries))
	}
	if len(entries[0].Matches) != 1 {
		t.Fatalf("v4 matches = %+v, want 1", entries[0].Matches)
	}
	m4 := entries[0].Matches[0]
	if m4.ID != "2410cbbd" || m4.RuleID != "11000000" || m4.RuleType != models.RuleTypeSubnet || m4.Rule != "155.133.224.0/19" || m4.Domain != "155.133.230.5" {
		t.Errorf("v4 match = %+v", m4)
	}
	if len(entries[0].Addrs) != 1 || entries[0].Addrs[0] != netip.MustParseAddr("155.133.230.5") {
		t.Errorf("v4 addrs = %v", entries[0].Addrs)
	}

	if len(entries[1].Matches) != 1 {
		t.Fatalf("v6 matches = %+v, want 1", entries[1].Matches)
	}
	m6 := entries[1].Matches[0]
	if m6.ID != "2410cbbd" || m6.RuleID != "12000000" || m6.RuleType != models.RuleTypeSubnet6 || m6.Rule != "2001:db8::/32" || m6.Domain != "2001:db8::5" {
		t.Errorf("v6 match = %+v", m6)
	}
}

func TestCanReuseMatches(t *testing.T) {
	noMatch := dnsMatchCache{valid: true, names: []string{"cdn.net", "a.com"}}
	if !canReuseMatches([]string{"a.com", "cdn.net"}, noMatch) {
		t.Error("unmatched superset should be reusable regardless of order")
	}
	if canReuseMatches([]string{"a.com", "other.net"}, noMatch) {
		t.Error("name outside cached set must not reuse")
	}

	withMatch := dnsMatchCache{valid: true, names: []string{"cdn.net", "a.com"}, matches: make([]routing.Match, 1)}
	if !canReuseMatches([]string{"cdn.net", "a.com"}, withMatch) {
		t.Error("exact slice must reuse")
	}
	if canReuseMatches([]string{"a.com", "cdn.net"}, withMatch) {
		t.Error("different order with matches must not reuse")
	}
	if canReuseMatches([]string{"cdn.net"}, dnsMatchCache{}) {
		t.Error("invalid cache must not reuse")
	}
}
