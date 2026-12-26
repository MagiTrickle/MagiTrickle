package magitrickle

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"magitrickle/routing"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

var hexDigits = []byte("0123456789abcdef")

func formatID(id uint16) string {
	return string([]byte{
		hexDigits[id>>12&0xf],
		hexDigits[id>>8&0xf],
		hexDigits[id>>4&0xf],
		hexDigits[id&0xf],
	})
}

func normalizeDomain(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

func (a *App) startDNSListeners(ctx context.Context, errChan chan error) {
	go func() {
		addr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", a.cfg().DNSProxy.Host.Address, a.cfg().DNSProxy.Host.Port))
		if err != nil {
			errChan <- fmt.Errorf("failed to resolve udp address: %v", err)
			return
		}
		if err = a.dnsMITM.ListenUDP(ctx, addr); err != nil {
			errChan <- fmt.Errorf("failed to serve DNS UDP proxy: %v", err)
		}
	}()

	go func() {
		addr, err := net.ResolveTCPAddr("tcp", fmt.Sprintf("%s:%d", a.cfg().DNSProxy.Host.Address, a.cfg().DNSProxy.Host.Port))
		if err != nil {
			errChan <- fmt.Errorf("failed to resolve tcp address: %v", err)
			return
		}
		if err = a.dnsMITM.ListenTCP(ctx, addr); err != nil {
			errChan <- fmt.Errorf("failed to serve DNS TCP proxy: %v", err)
		}
	}()
}

// dnsRequestHook обрабатывает DNS-запросы, пришедшие в прокси.
func (a *App) dnsRequestHook(clientAddr net.Addr, reqMsg dns.Msg, network string) (*dns.Msg, *dns.Msg, error) {
	logQuestions(reqMsg, clientAddr, network)
	if fake := a.fakePTR(reqMsg); fake != nil {
		return nil, fake, nil
	}
	return nil, nil, nil
}

// dnsResponseHook обрабатывает ответы, полученные прокси от upstream.
func (a *App) dnsResponseHook(clientAddr net.Addr, reqMsg dns.Msg, respMsg dns.Msg, network string) (*dns.Msg, error) {
	reply, changed := a.processResponse(respMsg, clientAddr, network, true)
	if !changed {
		return nil, nil
	}
	return &reply, nil
}

// processResponse маршрутизирует и журналирует ответ в том виде, в каком его получит клиент, и возвращает этот вид;
// changed — отличается ли он от исходного. При canModify == false ответ уйдёт как есть.
func (a *App) processResponse(msg dns.Msg, clientAddr net.Addr, network string, canModify bool) (reply dns.Msg, changed bool) {
	capture := a.dnsJournal.State()
	dropped := false
	if canModify && !a.cfg().DNSProxy.DisableDropAAAA {
		// Only what the client will actually receive is routed: a dropped AAAA must not end up in an ipset.
		msg, dropped = withoutAAAA(msg)
	}
	faked := false
	var matched dnsMatchCache
	if a.fakeIP != nil && msg.Rcode == dns.RcodeSuccess && len(msg.Question) == 1 {
		msg, faked, matched = a.handleFakeIP(msg, clientAddr, network, canModify)
	} else {
		matched = a.handleMessage(msg, clientAddr, network)
	}
	if capture.Enabled {
		a.recordJournal(capture.Epoch, msg, clientAddr, network, dropped, matched)
	}
	return msg, dropped || faked
}

// dnsQueueHook делает то же, что оба хука прокси, но по одному ответу из очереди; возвращает замену ответа или nil.
// PTR не подменяется: ответ DNS-сервера уже есть и верен.
func (a *App) dnsQueueHook(clientAddr net.Addr, msg *dns.Msg, network string, canModify bool) *dns.Msg {
	logQuestions(*msg, clientAddr, network)

	reply, changed := a.processResponse(*msg, clientAddr, network, canModify)
	if !changed {
		return nil
	}
	return &reply
}

func logQuestions(msg dns.Msg, clientAddr net.Addr, network string) {
	if !log.Debug().Enabled() {
		return
	}
	clientAddrStr := addrString(clientAddr)
	idStr := formatID(msg.Id)

	log.Debug().
		Str("id", idStr).
		Str("clientAddr", clientAddrStr).
		Str("network", network).
		Msg("request received")

	for _, q := range msg.Question {
		log.Debug().
			Str("id", idStr).
			Str("name", q.Name).
			Int("qtype", int(q.Qtype)).
			Int("qclass", int(q.Qclass)).
			Str("clientAddr", clientAddrStr).
			Str("network", network).
			Msg("requested record")
	}
}

// fakePTR возвращает NXDOMAIN на одиночный PTR-вопрос к прокси, если не выключен DisableFakePTR; иначе nil.
func (a *App) fakePTR(msg dns.Msg) *dns.Msg {
	if a.cfg().DNSProxy.DisableFakePTR || len(msg.Question) != 1 || msg.Question[0].Qtype != dns.TypePTR {
		return nil
	}
	return &dns.Msg{
		MsgHdr: dns.MsgHdr{
			Id:                 msg.Id,
			Response:           true,
			RecursionAvailable: true,
			Rcode:              dns.RcodeNameError,
		},
		Question: msg.Question,
	}
}

// withoutAAAA убирает из ответа записи AAAA; dropped — были ли они.
func withoutAAAA(msg dns.Msg) (filtered dns.Msg, dropped bool) {
	answers := make([]dns.RR, 0, len(msg.Answer))
	for _, answer := range msg.Answer {
		if answer.Header().Rrtype != dns.TypeAAAA {
			answers = append(answers, answer)
		}
	}
	dropped = len(answers) != len(msg.Answer)
	msg.Answer = answers
	return msg, dropped
}

type domainAddressBatch struct {
	name  string
	addrs []routing.Address
}

func appendDomainAddress(batches []domainAddressBatch, domainName string, addr routing.Address) []domainAddressBatch {
	for i := range batches {
		if batches[i].name == domainName {
			batches[i].addrs = append(batches[i].addrs, addr)
			return batches
		}
	}
	return append(batches, domainAddressBatch{
		name:  domainName,
		addrs: []routing.Address{addr},
	})
}

// handleMessage обрабатывает полученное DNS-сообщение, батчируя адреса ответа
// по домену-владельцу для одного прохода по правилам маршрутизации.
func (a *App) handleMessage(msg dns.Msg, clientAddr net.Addr, network string) dnsMatchCache {
	if msg.Rcode != dns.RcodeSuccess {
		log.Warn().
			Str("id", formatID(msg.Id)).
			Str("clientAddr", addrString(clientAddr)).
			Str("network", network).
			Msg("unprocessable response")
		return dnsMatchCache{}
	}

	debugEnabled := log.Debug().Enabled()
	var idStr, clientAddrStr string
	if debugEnabled {
		idStr = formatID(msg.Id)
		clientAddrStr = addrString(clientAddr)
	}

	extraTTL := uint32(a.cfg().Netfilter.IPSet.AdditionalTTL.Seconds())
	table := a.routing.Load()
	var batches []domainAddressBatch

	for _, rr := range msg.Answer {
		if rr == nil {
			continue
		}

		switch v := rr.(type) {
		case *dns.A:
			domainName := normalizeDomain(v.Hdr.Name)
			if len(v.A) != net.IPv4len {
				log.Warn().
					Str("id", formatID(msg.Id)).
					Str("name", domainName).
					Str("address", v.A.String()).
					Int("ttl", int(v.Hdr.Ttl)).
					Str("clientAddr", addrString(clientAddr)).
					Str("network", network).
					Msg("unprocessable A response")
				continue
			}
			if debugEnabled {
				log.Debug().
					Str("id", idStr).
					Str("name", domainName).
					Str("address", v.A.String()).
					Int("ttl", int(v.Hdr.Ttl)).
					Str("clientAddr", clientAddrStr).
					Str("network", network).
					Msg("processing A record")
			}
			ttlDuration := v.Hdr.Ttl + extraTTL
			a.recordsCache.AddAddress(domainName, v.A, ttlDuration)
			if table != nil {
				batches = appendDomainAddress(batches, domainName, routing.Address{IP: v.A, TTL: ttlDuration})
			}

		case *dns.AAAA:
			domainName := normalizeDomain(v.Hdr.Name)
			if len(v.AAAA) != net.IPv6len {
				log.Warn().
					Str("id", formatID(msg.Id)).
					Str("name", domainName).
					Str("address", v.AAAA.String()).
					Int("ttl", int(v.Hdr.Ttl)).
					Str("clientAddr", addrString(clientAddr)).
					Str("network", network).
					Msg("unprocessable AAAA response")
				continue
			}
			if debugEnabled {
				log.Debug().
					Str("id", idStr).
					Str("name", domainName).
					Str("address", v.AAAA.String()).
					Int("ttl", int(v.Hdr.Ttl)).
					Str("clientAddr", clientAddrStr).
					Str("network", network).
					Msg("processing AAAA record")
			}
			ttlDuration := v.Hdr.Ttl + extraTTL
			a.recordsCache.AddAddress(domainName, v.AAAA, ttlDuration)
			if table != nil {
				batches = appendDomainAddress(batches, domainName, routing.Address{IP: v.AAAA, TTL: ttlDuration})
			}

		case *dns.CNAME:
			domainName := normalizeDomain(v.Hdr.Name)
			targetName := normalizeDomain(v.Target)
			if debugEnabled {
				log.Debug().
					Str("id", idStr).
					Str("name", domainName).
					Str("cname", targetName).
					Int("ttl", int(v.Hdr.Ttl)).
					Str("clientAddr", clientAddrStr).
					Str("network", network).
					Msg("processing CNAME record")
			}
			ttlDuration := v.Hdr.Ttl + extraTTL
			a.recordsCache.AddAlias(domainName, targetName, ttlDuration)
			if table == nil {
				continue
			}
			// Адреса цели уже могли быть в кэше: направляем их через группы,
			// которые совпали с новым псевдонимом.
			cached := a.recordsCache.GetAddresses(domainName)
			if len(cached) == 0 {
				continue
			}
			now := time.Now()
			addresses := make([]routing.Address, 0, len(cached))
			for _, address := range cached {
				if ttl := address.Deadline.Sub(now).Seconds(); ttl > 0 {
					addresses = append(addresses, routing.Address{IP: address.Address, TTL: uint32(ttl)})
				}
			}
			if len(addresses) > 0 {
				table.AddAddresses(a.recordsCache.GetAliases(domainName), addresses)
			}
		}
	}

	if table == nil || len(batches) == 0 {
		return dnsMatchCache{}
	}
	var cached dnsMatchCache
	for _, b := range batches {
		aliases := a.recordsCache.GetAliases(b.name)
		matches := table.AddAddresses(aliases, b.addrs)
		if len(batches) == 1 {
			cached = dnsMatchCache{valid: true, names: aliases, matches: matches}
		}
	}
	return cached
}

// addrString возвращает адрес клиента строкой; для nil — пустую.
func addrString(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	return addr.String()
}
