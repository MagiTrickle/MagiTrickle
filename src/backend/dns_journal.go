package magitrickle

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"magitrickle/routing"
	"magitrickle/utils/dnsJournal"

	"github.com/miekg/dns"
)

// dnsMatchCache хранит результат сопоставления имён из Table.AddAddresses,
// чтобы recordJournal не проходил повторно по всем наборам правил, когда
// subnet-правил нет. При FakeIP в addrs лежат настоящие адреса ответа
// (hasAddrs == true), потому что в msg.Answer уже подставлены подменные.
type dnsMatchCache struct {
	valid    bool
	hasAddrs bool
	names    []string
	addrs    []netip.Addr
	matches  []routing.Match
}

type dnsCapture struct {
	epoch     string
	seen      time.Time
	questions []dns.Question
}

func (a *App) beginCapture(questions []dns.Question) dnsCapture {
	state := a.dnsJournal.State()
	if !state.Enabled || len(questions) == 0 {
		return dnsCapture{}
	}
	return dnsCapture{epoch: state.Epoch, seen: time.Now(), questions: questions}
}

func (c dnsCapture) enabled() bool { return c.epoch != "" }

// Вопросы берём из запроса, даже если сервер не ответил или не вернул
// секцию Question. В DNS один набор ответов на весь пакет. Подробности
// сохраняем один раз, чтобы не размножать большой ответ на каждый вопрос.
func (a *App) recordJournal(c dnsCapture, msg *dns.Msg, clientAddr net.Addr, network string, droppedAAAA bool, cached dnsMatchCache) {
	if a.dnsJournal.State().Epoch != c.epoch {
		return
	}
	rcode := "NO_RESPONSE"
	if msg != nil {
		rcode = dns.RcodeToString[msg.Rcode]
	}
	entry := dnsJournal.Entry{Time: c.seen, Client: addrString(clientAddr), Network: network, Rcode: rcode}
	for i, q := range c.questions {
		entry.Name = normalizeDomain(q.Name)
		if q.Name == "." {
			entry.Name = "."
		}
		entry.Type = dns.Type(q.Qtype).String()
		if i == 0 && msg != nil {
			detailed := entry
			detailed.DroppedAAAA = droppedAAAA
			a.fillJournalAnswer(&detailed, msg, cached)
			a.dnsJournal.Add(c.epoch, detailed)
		} else {
			a.dnsJournal.Add(c.epoch, entry)
		}
	}
}

func (a *App) fillJournalAnswer(entry *dnsJournal.Entry, msg *dns.Msg, cached dnsMatchCache) {
	name := entry.Name
	names := []string{name}
	var addrs []netip.Addr
	if cached.hasAddrs {
		addrs = cached.addrs
	}
	answers := make([]dnsJournal.Answer, 0, len(msg.Answer))
	for _, rr := range msg.Answer {
		if rr == nil {
			continue
		}
		header := rr.Header()
		answer := dnsJournal.Answer{
			Name: normalizeDomain(header.Name),
			Type: dns.Type(header.Rrtype).String(),
			TTL:  header.Ttl,
		}
		switch v := rr.(type) {
		case *dns.A:
			answer.Value = v.A.String()
		case *dns.AAAA:
			answer.Value = v.AAAA.String()
		case *dns.CNAME:
			answer.Value = normalizeDomain(v.Target)
			names = appendName(names, answer.Value)
		default:
			answer.Value = strings.TrimPrefix(rr.String(), header.String())
		}
		if !cached.hasAddrs {
			if addr, ok := recordAddr(rr); ok {
				addrs = append(addrs, addr)
			}
		}
		names = appendName(names, answer.Name)
		answers = append(answers, answer)
	}

	table := a.routing.Load()
	var matches []dnsJournal.Match
	if (len(addrs) == 0 || table == nil || !table.HasSubnets()) && canReuseMatches(names, cached) {
		matches = journalMatches(cached.matches)
	} else if table != nil {
		matches = journalMatches(table.Match(names, addrs))
	}

	entry.Answers = answers
	entry.Names = names
	entry.Addrs = addrs
	entry.Matches = matches
}

func canReuseMatches(names []string, cached dnsMatchCache) bool {
	if !cached.valid {
		return false
	}
	if slices.Equal(names, cached.names) {
		return true
	}
	// Если по надмножеству имён не совпал ни один набор правил, по подмножеству тоже пусто.
	if len(cached.matches) == 0 {
		for _, n := range names {
			if !slices.Contains(cached.names, n) {
				return false
			}
		}
		return true
	}
	return false
}

// MatchDNS возвращает наборы правил, под которые сейчас подпадает хотя бы
// одно из имён или адресов, в порядке применения: действует последний.
func (a *App) MatchDNS(names []string, addrs []netip.Addr) []dnsJournal.Match {
	table := a.routing.Load()
	if table == nil {
		return nil
	}
	return journalMatches(table.Match(names, addrs))
}

func journalMatches(src []routing.Match) []dnsJournal.Match {
	if len(src) == 0 {
		return nil
	}
	matches := make([]dnsJournal.Match, len(src))
	for i, match := range src {
		matches[i] = dnsJournal.Match{
			Subscription: match.Subscription,
			ID:           match.RuleSetID.String(),
			Name:         match.RuleSetName,
			RuleID:       match.Rule.ID.String(),
			RuleType:     match.Rule.Type,
			Rule:         match.Rule.Rule,
			Domain:       match.Name,
		}
	}
	return matches
}

func appendName(names []string, name string) []string {
	if name == "" || slices.Contains(names, name) {
		return names
	}
	return append(names, name)
}
