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

// recordJournal записывает в журнал ответ, который получит клиент, и
// наборы правил, под которые он подпал. Пишутся только вопросы A, AAAA и
// CNAME — остальные на маршрутизацию не влияют.
func (a *App) recordJournal(msg dns.Msg, clientAddr net.Addr, network string, droppedAAAA bool, cached dnsMatchCache) {
	if !a.dnsJournal.Recording() || len(msg.Question) == 0 {
		return
	}
	question := msg.Question[0]
	switch question.Qtype {
	case dns.TypeA, dns.TypeAAAA, dns.TypeCNAME:
	default:
		return
	}

	name := normalizeDomain(question.Name)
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
			Type: dns.TypeToString[header.Rrtype],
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

	entry := dnsJournal.Entry{
		Time:        time.Now(),
		Client:      addrString(clientAddr),
		Network:     network,
		Name:        name,
		Type:        dns.TypeToString[question.Qtype],
		Rcode:       dns.RcodeToString[msg.Rcode],
		Answers:     answers,
		DroppedAAAA: droppedAAAA,
		Names:       names,
		Addrs:       addrs,
		Matches:     matches,
	}
	a.dnsJournal.AddIfRecording(entry)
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
