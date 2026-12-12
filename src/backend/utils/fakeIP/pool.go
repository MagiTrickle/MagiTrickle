// Package fakeIP выдаёт доменам подменные адреса из пула и держит их трансляцию в настоящие, пока адрес может быть
// в кэше клиента.
package fakeIP

import (
	"context"
	"crypto/rand"
	"errors"
	"net/netip"
	"sync"
	"time"

	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
)

var (
	ErrExhausted    = errors.New("fake IP pool is exhausted")
	ErrNotInstalled = errors.New("fake IP translation was not installed")
)

// releaseGrace — сколько адрес держится сверх срока: его запись в ipset не должна пережить трансляцию.
const releaseGrace = time.Minute

// NAT применяет трансляции (см. netfilterTools.FakeNAT).
type NAT interface {
	Add(mappings []netfilterTools.NATMapping) error
	Set(mappings []netfilterTools.NATMapping) error
}

// key — за что выдаётся адрес: один настоящий адрес у разных доменов получает разные подменные.
type key struct {
	name string
	real netip.Addr
}

type lease struct {
	key      key
	fake     netip.Addr
	deadline time.Time
	// installed — трансляция действует.
	installed bool
}

// Pool выдаёт подменные адреса. Трансляции применяются пачкой: пока идёт одна запись в iptables, следующие копятся в
// pending и уходят вместе, иначе десятки параллельных DNS-ответов ждали бы её каждый по очереди.
type Pool struct {
	prefixes []netip.Prefix
	nat      NAT
	now      func() time.Time

	// natMu упорядочивает обращения к nat; берётся раньше mu. Под mu к nat не обращаются.
	natMu sync.Mutex

	mu sync.Mutex
	// used — занятые адреса; leases — действующие выдачи. Просроченная выдача покидает used, только когда её
	// трансляция снята: иначе адрес достался бы другому домену вместе со старой трансляцией.
	used    map[netip.Addr]*lease
	leases  map[key]*lease
	pending []*lease
	// cursor — следующий кандидат для IPv4 [0] и IPv6 [1].
	cursor [2]netip.Addr
}

// New создаёт пул. Выдача идёт по кругу со случайного места: после перезапуска адрес из кэша клиента скорее
// окажется ничьим, чем приведёт на чужой сервер.
func New(prefixes []netip.Prefix, nat NAT) *Pool {
	p := &Pool{
		prefixes: prefixes,
		nat:      nat,
		now:      time.Now,
		used:     make(map[netip.Addr]*lease),
		leases:   make(map[key]*lease),
	}
	for _, prefix := range prefixes {
		if i := family(prefix.Addr()); !p.cursor[i].IsValid() {
			p.cursor[i] = randomAddr(prefix)
		}
	}
	return p
}

func family(addr netip.Addr) int {
	if addr.Is4() {
		return 0
	}
	return 1
}

func randomAddr(prefix netip.Prefix) netip.Addr {
	b := prefix.Addr().AsSlice()
	random := make([]byte, len(b))
	_, _ = rand.Read(random)
	for i := range b {
		hostMask := byte(0xff)
		if fixed := prefix.Bits() - i*8; fixed >= 8 {
			hostMask = 0
		} else if fixed > 0 {
			hostMask = 0xff >> fixed
		}
		b[i] |= random[i] & hostMask
	}
	addr, _ := netip.AddrFromSlice(b)
	return addr
}

// Supports сообщает, есть ли в пуле адреса того же семейства, что и addr.
func (p *Pool) Supports(addr netip.Addr) bool {
	return p.cursor[family(addr)].IsValid()
}

// Contains сообщает, принадлежит ли адрес пулу.
func (p *Pool) Contains(addr netip.Addr) bool {
	for _, prefix := range p.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Assign возвращает для каждого настоящего адреса домена name подменный, уже с действующей трансляцией, и продлевает
// его на ttl. Если для адреса это не удалось, на его месте нулевой netip.Addr, а ошибка — причина.
func (p *Pool) Assign(name string, reals []netip.Addr, ttl time.Duration) ([]netip.Addr, error) {
	var errs []error
	leases := make([]*lease, len(reals))
	installed := true

	p.mu.Lock()
	deadline := p.now().Add(ttl)
	for i, real := range reals {
		k := key{name: name, real: real}
		l := p.leases[k]
		if l == nil {
			fake, ok := p.allocate(real)
			if !ok {
				errs = append(errs, ErrExhausted)
				continue
			}
			l = &lease{key: k, fake: fake}
			p.leases[k], p.used[fake] = l, l
			p.pending = append(p.pending, l)
		}
		if deadline.After(l.deadline) {
			l.deadline = deadline
		}
		leases[i] = l
		installed = installed && l.installed
	}
	p.mu.Unlock()

	if !installed {
		// Наши трансляции применит либо flush здесь, либо тот, кого мы ждём на natMu.
		p.natMu.Lock()
		if err := p.flush(); err != nil {
			errs = append(errs, err)
		}
		p.natMu.Unlock()
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	fakes := make([]netip.Addr, len(reals))
	for i, l := range leases {
		if l == nil {
			continue
		}
		if !l.installed {
			errs = append(errs, ErrNotInstalled)
			continue
		}
		fakes[i] = l.fake
	}
	return fakes, errors.Join(errs...)
}

// flush применяет накопленные трансляции. Вызывается под natMu.
func (p *Pool) flush() error {
	p.mu.Lock()
	batch := p.pending
	p.pending = nil
	p.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}

	err := p.nat.Add(mappings(batch))

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range batch {
		if err != nil {
			// Часть пачки могла примениться, поэтому адрес вернёт в пул release, переписав цепочку.
			delete(p.leases, l.key)
			continue
		}
		l.installed = true
	}
	return err
}

// allocate ищет свободный адрес семейства real. Вызывается под mu.
func (p *Pool) allocate(real netip.Addr) (netip.Addr, bool) {
	cursor := &p.cursor[family(real)]
	if !cursor.IsValid() {
		return netip.Addr{}, false
	}
	// Среди len(used)+1 разных адресов хотя бы один свободен; если адресов меньше, перебор вернётся к занятым.
	for range len(p.used) + 1 {
		candidate := *cursor
		*cursor = p.next(candidate)
		if _, ok := p.used[candidate]; !ok {
			return candidate, true
		}
	}
	return netip.Addr{}, false
}

// next возвращает адрес, следующий за addr: за концом подсети — начало следующей подсети того же семейства.
func (p *Pool) next(addr netip.Addr) netip.Addr {
	for i, prefix := range p.prefixes {
		if !prefix.Contains(addr) {
			continue
		}
		if next := addr.Next(); prefix.Contains(next) {
			return next
		}
		for j := 1; j <= len(p.prefixes); j++ {
			if start := p.prefixes[(i+j)%len(p.prefixes)].Addr(); start.Is4() == addr.Is4() {
				return start
			}
		}
	}
	return addr
}

// Run освобождает просроченные адреса раз в interval, пока не отменён ctx.
func (p *Pool) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.release(); err != nil && ctx.Err() == nil {
				log.Error().Err(err).Msg("failed to remove expired fake IP translations, will retry")
			}
		}
	}
}

// release снимает трансляции просроченных адресов и возвращает их в пул.
func (p *Pool) release() error {
	p.natMu.Lock()
	defer p.natMu.Unlock()

	p.mu.Lock()
	border := p.now().Add(-releaseGrace)
	var expired, live []*lease
	for _, l := range p.used {
		switch {
		case p.leases[l.key] != l:
			expired = append(expired, l) // не снялась в прошлый раз
		case l.installed && l.deadline.Before(border):
			delete(p.leases, l.key)
			expired = append(expired, l)
		case l.installed:
			live = append(live, l)
		}
	}
	p.mu.Unlock()
	if len(expired) == 0 {
		return nil
	}

	if err := p.nat.Set(mappings(live)); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range expired {
		delete(p.used, l.fake)
	}
	return nil
}

func mappings(leases []*lease) []netfilterTools.NATMapping {
	list := make([]netfilterTools.NATMapping, len(leases))
	for i, l := range leases {
		list[i] = netfilterTools.NATMapping{Fake: l.fake, Real: l.key.real}
	}
	return list
}
