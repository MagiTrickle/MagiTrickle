package magitrickle

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"magitrickle/models"
	"magitrickle/routing"
	"magitrickle/utils/fakeIP"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

const (
	// fakeIPMaxTTL ограничивает TTL подменных записей: после перезапуска трансляций нет, и клиент должен скоро
	// переспросить.
	fakeIPMaxTTL = 60
	// fakeIPReleaseInterval — как часто освобождать просроченные адреса.
	fakeIPReleaseInterval = 30 * time.Second
)

// startFakeIP включает подмену адресов, если она задана в настройках. Вызывается до перехвата DNS и создания маршрутов.
func (a *App) startFakeIP(ctx context.Context) (stop func(), err error) {
	a.fakeIP = nil
	cfg := a.cfg()
	if !cfg.DNSProxy.FakeIP.Enabled {
		return func() {}, nil
	}

	prefixes, err := parseFakeIPPool(cfg.DNSProxy.FakeIP.Pool)
	if err != nil {
		return nil, err
	}
	// Без iptables семейства транслировать его адреса некому.
	prefixes = slices.DeleteFunc(prefixes, func(prefix netip.Prefix) bool {
		if prefix.Addr().Is4() {
			return a.nfHelper.IPTables4 == nil
		}
		return a.nfHelper.IPTables6 == nil
	})
	warnFakeIPOverlap(prefixes)

	for _, ipt := range a.nfHelper.Enabled() {
		if err := ipt.RegisterChainPatch("nat", "OUTPUT"); err != nil {
			return nil, fmt.Errorf("failed to register chain: %w", err)
		}
		if err := ipt.RegisterChainPatch("filter", "OUTPUT"); err != nil {
			return nil, fmt.Errorf("failed to register chain: %w", err)
		}
	}
	a.nfHelper.FakeIP = true
	nat := a.nfHelper.FakeNAT("FAKEIP", prefixes)
	if err := nat.Enable(); err != nil {
		return nil, fmt.Errorf("failed to enable fake IP translation: %w", err)
	}
	pool := fakeIP.New(prefixes, nat)
	go pool.Run(ctx, fakeIPReleaseInterval)
	a.fakeIP = pool

	log.Warn().
		Str("mode", cfg.DNSProxy.FakeIP.Mode).
		Uint("maxAddresses", cfg.DNSProxy.FakeIP.MaxAddresses).
		Strs("pool", cfg.DNSProxy.FakeIP.Pool).
		Msg("experimental fake IP is enabled")
	return func() { _ = nat.Disable() }, nil
}

// warnFakeIPOverlap предупреждает о пуле поверх сети роутера: её клиенты искали бы подменный адрес у себя в сегменте.
func warnFakeIPOverlap(prefixes []netip.Prefix) {
	for _, own := range ownPrefixes() {
		for _, prefix := range prefixes {
			if prefix.Overlaps(own) {
				log.Warn().Str("pool", prefix.String()).Str("network", own.String()).
					Msg("fake IP pool overlaps a network of this router, change app.dnsProxy.fakeIP.pool")
			}
		}
	}
}

// ownPrefixes возвращает адреса интерфейсов роутера с длинами префиксов их сетей.
func ownPrefixes() []netip.Prefix {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		log.Warn().Err(err).Msg("failed to list interface addresses")
		return nil
	}
	var prefixes []netip.Prefix
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes
}

// fakeAnswer — адресная запись ответа.
type fakeAnswer struct {
	rr   dns.RR
	real netip.Addr
	fake netip.Addr // нулевой — запись остаётся с настоящим адресом
	drop bool
}

// handleFakeIP обрабатывает успешный ответ с подменой адресов (handleMessage — без неё).
//
// Адреса записываются за именем из вопроса, а не из самой записи: разные домены на одном CDN часто указывают на одно
// имя через CNAME, и по нему их не различить.
func (a *App) handleFakeIP(msg dns.Msg, clientAddr net.Addr, network string, canModify bool) (reply dns.Msg, changed bool, matched dnsMatchCache) {
	cfg := a.cfg()
	extraTTL := uint32(cfg.Netfilter.IPSet.AdditionalTTL.Seconds())
	name := normalizeDomain(msg.Question[0].Name)
	names := []string{name}
	var answers []*fakeAnswer
	byRR := make(map[dns.RR]*fakeAnswer)
	for _, rr := range msg.Answer {
		if rr == nil {
			continue
		}
		owner := normalizeDomain(rr.Header().Name)
		names = appendName(names, owner)
		if cname, ok := rr.(*dns.CNAME); ok {
			target := normalizeDomain(cname.Target)
			names = appendName(names, target)
			a.recordsCache.AddAlias(owner, target, cname.Hdr.Ttl+extraTTL)
		}
		if real, ok := recordAddr(rr); ok {
			answer := &fakeAnswer{rr: rr, real: real}
			answers = append(answers, answer)
			byRR[rr] = answer
		}
	}
	for _, alias := range a.recordsCache.GetAliases(name) {
		names = appendName(names, alias)
	}

	if canModify {
		changed = a.assignFakes(name, names, answers)
		out := make([]dns.RR, 0, len(msg.Answer))
		for _, rr := range msg.Answer {
			if rr == nil {
				continue
			}
			switch answer := byRR[rr]; {
			case answer == nil:
				if stripped := a.withoutAddrHints(rr, names); stripped != nil {
					rr, changed = stripped, true
				}
			case answer.drop:
				continue
			case answer.fake.IsValid():
				rr = fakeRecord(rr, answer.fake)
			}
			out = append(out, rr)
		}
		msg.Answer = out
		if changed {
			// Дополнительная секция могла бы выдать клиенту настоящий адрес.
			msg.Extra = slices.DeleteFunc(slices.Clone(msg.Extra), func(rr dns.RR) bool {
				_, ok := recordAddr(rr)
				return ok
			})
		}
	}

	table := a.routing.Load()
	debugEnabled := log.Debug().Enabled()
	var idStr, clientAddrStr string
	if debugEnabled {
		idStr = formatID(msg.Id)
		clientAddrStr = addrString(clientAddr)
	}
	var routed []routing.Address
	var reals []netip.Addr
	if len(answers) > 0 {
		reals = make([]netip.Addr, 0, len(answers))
		if table != nil {
			routed = make([]routing.Address, 0, len(answers))
		}
	}
	for _, answer := range answers {
		if answer.drop {
			continue
		}
		reals = append(reals, answer.real)
		ttl := answer.rr.Header().Ttl + extraTTL
		if answer.fake.IsValid() {
			// 0 для ipset — «бессрочно», а подменный адрес потом достанется другому домену.
			ttl = max(ttl, 1)
		}
		address := routing.Address{IP: answer.real.AsSlice(), TTL: ttl}
		if answer.fake.IsValid() {
			address.IP, address.Real = answer.fake.AsSlice(), answer.real.AsSlice()
		}
		if debugEnabled {
			log.Debug().
				Str("id", idStr).
				Str("name", name).
				Str("address", address.IP.String()).
				Str("realAddress", answer.real.String()).
				Int("ttl", int(answer.rr.Header().Ttl)).
				Str("clientAddr", clientAddrStr).
				Str("network", network).
				Msg("processing address record")
		}
		a.recordsCache.AddFakeAddress(name, address.IP, address.Real, ttl)
		if table != nil {
			routed = append(routed, address)
		}
	}
	matched = dnsMatchCache{hasAddrs: true, addrs: reals}
	if table != nil && len(routed) > 0 {
		matched.valid = true
		matched.names = names
		matched.matches = table.AddAddresses(names, routed)
	}
	return msg, changed, matched
}

// assignFakes решает, какие адреса подменить и какие отбросить (MaxAddresses), и получает подменные из пула.
func (a *App) assignFakes(name string, names []string, answers []*fakeAnswer) (changed bool) {
	if len(answers) == 0 {
		return false
	}
	reals := make([]netip.Addr, len(answers))
	for i, answer := range answers {
		reals[i] = answer.real
	}
	eligible := a.fakeEligible(names, reals)

	limit := a.cfg().DNSProxy.FakeIP.MaxAddresses
	var chosen []*fakeAnswer
	var chosenReals []netip.Addr
	var ttl uint32
	var count [2]uint // выбрано адресов IPv4 и IPv6
	for i, answer := range answers {
		if !eligible[i] {
			continue
		}
		family := 0
		if answer.real.Is6() {
			family = 1
		}
		if limit > 0 && count[family] >= limit {
			answer.drop, changed = true, true
			continue
		}
		count[family]++
		chosen = append(chosen, answer)
		chosenReals = append(chosenReals, answer.real)
		ttl = max(ttl, answer.rr.Header().Ttl)
	}
	if len(chosen) == 0 {
		return changed
	}

	lifetime := time.Duration(ttl)*time.Second + a.cfg().Netfilter.IPSet.AdditionalTTL
	fakes, err := a.fakeIP.Assign(name, chosenReals, lifetime)
	if err != nil {
		// DNS важнее подмены: клиент получит настоящий адрес.
		log.Error().Err(err).Str("name", name).Msg("failed to assign fake IP, answering with the real address")
	}
	for i, answer := range chosen {
		answer.fake = fakes[i]
		changed = changed || fakes[i].IsValid()
	}
	return changed
}

// fakeEligible сообщает для каждого адреса ответа с именами names, подменять ли его.
func (a *App) fakeEligible(names []string, reals []netip.Addr) []bool {
	eligible := make([]bool, len(reals))
	if table := a.routing.Load(); table != nil {
		eligible = table.Routed(names, reals)
	}

	all := a.cfg().DNSProxy.FakeIP.Mode == models.FakeIPModeAll
	var own []netip.Prefix
	if all {
		own = ownPrefixes()
	}
	for i, real := range reals {
		switch {
		case !real.IsGlobalUnicast() || real.Is4In6() || !a.fakeIP.Supports(real) || a.fakeIP.Contains(real):
			// 0.0.0.0 и подобное — ответы блокировщиков, а не адреса.
			eligible[i] = false
		case all && !eligible[i]:
			// Адреса локальной сети и самого роутера без правил не подменяются: сервер из сегмента клиента отвечал
			// бы ему напрямую, минуя трансляцию, а проброс портов на свой внешний адрес не сработал бы.
			eligible[i] = !real.IsPrivate() &&
				!slices.ContainsFunc(own, func(prefix netip.Prefix) bool { return prefix.Addr() == real })
		}
	}
	return eligible
}

// withoutAddrHints возвращает копию записи HTTPS/SVCB без ipv4hint и ipv6hint, по которым клиент обошёл бы подмену;
// nil — запись остаётся как есть.
func (a *App) withoutAddrHints(rr dns.RR, names []string) dns.RR {
	var hints []netip.Addr
	isHint := func(kv dns.SVCBKeyValue) bool {
		var ips []net.IP
		switch hint := kv.(type) {
		case *dns.SVCBIPv4Hint:
			ips = hint.Hint
		case *dns.SVCBIPv6Hint:
			ips = hint.Hint
		default:
			return false
		}
		for _, ip := range ips {
			if addr, ok := netip.AddrFromSlice(ip); ok {
				hints = append(hints, addr.Unmap())
			}
		}
		return true
	}

	var stripped dns.RR
	var svcb *dns.SVCB
	switch v := rr.(type) {
	case *dns.HTTPS:
		https := dns.Copy(v).(*dns.HTTPS)
		stripped, svcb = https, &https.SVCB
	case *dns.SVCB:
		svcb = dns.Copy(v).(*dns.SVCB)
		stripped = svcb
	default:
		return nil
	}
	svcb.Value = slices.DeleteFunc(svcb.Value, isHint)
	if len(hints) == 0 || !slices.Contains(a.fakeEligible(names, hints), true) {
		return nil
	}
	return stripped
}

// recordAddr возвращает адрес из записи A или AAAA.
func recordAddr(rr dns.RR) (netip.Addr, bool) {
	switch v := rr.(type) {
	case *dns.A:
		addr, ok := netip.AddrFromSlice(v.A.To4())
		return addr, ok
	case *dns.AAAA:
		if len(v.AAAA) != net.IPv6len {
			return netip.Addr{}, false
		}
		return netip.AddrFromSlice(v.AAAA)
	}
	return netip.Addr{}, false
}

// fakeRecord возвращает копию записи A или AAAA с адресом fake.
func fakeRecord(rr dns.RR, fake netip.Addr) dns.RR {
	rr = dns.Copy(rr)
	rr.Header().Ttl = min(rr.Header().Ttl, fakeIPMaxTTL)
	switch v := rr.(type) {
	case *dns.A:
		v.A = fake.AsSlice()
	case *dns.AAAA:
		v.AAAA = fake.AsSlice()
	}
	return rr
}
