package recordsCache

import (
	"bytes"
	"context"
	"encoding/gob"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Address struct {
	Address net.IP
	// Real — настоящий адрес, если Address — подменный; иначе nil.
	Real     net.IP
	Deadline time.Time
}

type Alias struct {
	Alias    string
	Deadline time.Time
}

type Records struct {
	locker sync.RWMutex

	// Раздельные map'ы вместо map[string]interface{}
	addresses map[string][]*Address
	aliases   map[string]*Alias

	// Обратный индекс: alias → []domains, которые на него ссылаются
	reverseAliases map[string][]string

	nowFn func() time.Time
}

func (r *Records) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *Records) AddAlias(domainName, alias string, ttl uint32) {
	domainName = strings.ToLower(domainName)
	alias = strings.ToLower(alias)
	if domainName == alias {
		return
	}

	r.locker.Lock()
	defer r.locker.Unlock()

	deadline := r.now().Add(time.Duration(ttl) * time.Second)

	// Удаляем старый reverse alias если был
	if oldAlias, ok := r.aliases[domainName]; ok {
		r.removeReverseAlias(oldAlias.Alias, domainName)
	}

	r.aliases[domainName] = &Alias{
		Alias:    alias,
		Deadline: deadline,
	}

	// Добавляем reverse alias
	r.reverseAliases[alias] = append(r.reverseAliases[alias], domainName)
}

func (r *Records) removeReverseAlias(alias, domainName string) {
	domains := r.reverseAliases[alias]
	for i, d := range domains {
		if d == domainName {
			// Удаляем элемент без сохранения порядка
			domains[i] = domains[len(domains)-1]
			r.reverseAliases[alias] = domains[:len(domains)-1]
			break
		}
	}
	if len(r.reverseAliases[alias]) == 0 {
		delete(r.reverseAliases, alias)
	}
}

func (r *Records) AddAddress(domainName string, addr net.IP, ttl uint32) {
	r.AddFakeAddress(domainName, addr, nil, ttl)
}

// AddFakeAddress добавляет адрес addr, выданный клиенту вместо real.
func (r *Records) AddFakeAddress(domainName string, addr, real net.IP, ttl uint32) {
	domainName = strings.ToLower(domainName)
	r.locker.Lock()
	defer r.locker.Unlock()

	deadline := r.now().Add(time.Duration(ttl) * time.Second)

	addresses := r.addresses[domainName]
	for _, aRecord := range addresses {
		if bytes.Equal(aRecord.Address, addr) {
			aRecord.Deadline = deadline
			aRecord.Real = real
			return
		}
	}

	r.addresses[domainName] = append(addresses, &Address{
		Address:  addr,
		Real:     real,
		Deadline: deadline,
	})
}

// GetAliases возвращает все домены, которые ссылаются на данный (прямо или транзитивно)
func (r *Records) GetAliases(domainName string) []string {
	domainName = strings.ToLower(domainName)
	r.locker.RLock()
	defer r.locker.RUnlock()

	direct := r.reverseAliases[domainName]
	if len(direct) == 0 {
		return []string{domainName}
	}

	result := make([]string, 1, 1+len(direct))
	result[0] = domainName
	seen := make(map[string]struct{}, 1+len(direct))
	seen[domainName] = struct{}{}

	for head := 0; head < len(result); head++ {
		for _, pointing := range r.reverseAliases[result[head]] {
			if _, ok := seen[pointing]; ok {
				continue
			}
			seen[pointing] = struct{}{}
			result = append(result, pointing)
		}
	}

	return result
}

// GetAddresses возвращает непросроченные адреса домена, следуя по CNAME.
// Результат — копии, его можно читать без блокировки.
func (r *Records) GetAddresses(domainName string) []*Address {
	domainName = strings.ToLower(domainName)
	r.locker.RLock()
	defer r.locker.RUnlock()

	now := r.now()
	var seen map[string]struct{}

	for {
		if addresses, ok := r.addresses[domainName]; ok && len(addresses) > 0 {
			// Фильтруем просроченные адреса (только чтение, без удаления).
			// Возвращаем копии: AddAddress продлевает Deadline на месте, а
			// результат читают уже без блокировки.
			var valid []*Address
			for _, addr := range addresses {
				if !now.After(addr.Deadline) {
					address := *addr
					valid = append(valid, &address)
				}
			}
			if len(valid) > 0 {
				return valid
			}
		}

		alias, ok := r.aliases[domainName]
		if !ok || now.After(alias.Deadline) {
			return nil
		}

		// Защита от циклов
		if seen == nil {
			seen = map[string]struct{}{domainName: {}}
		}
		if _, ok := seen[alias.Alias]; ok {
			return nil
		}
		seen[alias.Alias] = struct{}{}
		domainName = alias.Alias
	}
}

// GetTargets возвращает имена, на которые по CNAME указывает домен, если адреса записаны за ним самим, а не за
// последним именем цепочки. Так их записывает fake IP: правило на цель CNAME должно находить и такие адреса.
func (r *Records) GetTargets(domainName string) []string {
	domainName = strings.ToLower(domainName)
	r.locker.RLock()
	defer r.locker.RUnlock()

	if len(r.addresses[domainName]) == 0 {
		return nil
	}
	alias, ok := r.aliases[domainName]
	if !ok {
		return nil
	}
	now := r.now()
	if now.After(alias.Deadline) {
		return nil
	}
	targets := []string{alias.Alias}
	next, ok := r.aliases[alias.Alias]
	if !ok || now.After(next.Deadline) || next.Alias == domainName || next.Alias == alias.Alias {
		return targets
	}
	seen := map[string]struct{}{domainName: {}, alias.Alias: {}}
	for {
		if _, ok := seen[next.Alias]; ok {
			return targets
		}
		seen[next.Alias] = struct{}{}
		targets = append(targets, next.Alias)
		next, ok = r.aliases[next.Alias]
		if !ok || now.After(next.Deadline) {
			return targets
		}
	}
}

func (r *Records) ListKnownDomains() []string {
	r.locker.RLock()
	defer r.locker.RUnlock()

	// Собираем уникальные домены из обоих map'ов
	domains := make(map[string]struct{}, len(r.addresses)+len(r.aliases))

	for name := range r.addresses {
		domains[name] = struct{}{}
	}

	for name := range r.aliases {
		domains[name] = struct{}{}
	}

	result := make([]string, 0, len(domains))
	for name := range domains {
		result = append(result, name)
	}
	return result
}

// cleanupRecords удаляет истёкшие записи
func (r *Records) cleanupRecords() {
	r.locker.Lock()
	defer r.locker.Unlock()

	now := r.now()

	// Очистка адресов
	for name, addresses := range r.addresses {
		idx := 0
		for _, addr := range addresses {
			if !now.After(addr.Deadline) {
				addresses[idx] = addr
				idx++
			}
		}
		if idx == 0 {
			delete(r.addresses, name)
		} else {
			r.addresses[name] = addresses[:idx]
		}
	}

	// Очистка алиасов
	for name, alias := range r.aliases {
		if now.After(alias.Deadline) {
			r.removeReverseAlias(alias.Alias, name)
			delete(r.aliases, name)
		}
	}
}

// StartCleanup запускает фоновую очистку с заданным интервалом
func (r *Records) StartCleanup(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				r.cleanupRecords()
			case <-ctx.Done():
				return
			}
		}
	}()
}

func New() *Records {
	return &Records{
		addresses:      make(map[string][]*Address),
		aliases:        make(map[string]*Alias),
		reverseAliases: make(map[string][]string),
	}
}

type cacheSnapshot struct {
	Addresses map[string][]cacheAddress
	Aliases   map[string]cacheAlias
}

type cacheAddress struct {
	IP       net.IP
	Deadline time.Time
}

type cacheAlias struct {
	Alias    string
	Deadline time.Time
}

// SaveFile atomically writes non-expired, non-FakeIP DNS cache entries to path.
func (r *Records) SaveFile(path string) error {
	r.locker.RLock()
	now := r.now()
	snap := cacheSnapshot{
		Addresses: make(map[string][]cacheAddress, len(r.addresses)),
		Aliases:   make(map[string]cacheAlias, len(r.aliases)),
	}
	for domain, addrs := range r.addresses {
		var live []cacheAddress
		for _, a := range addrs {
			if a.Real != nil || !a.Deadline.After(now) {
				continue
			}
			live = append(live, cacheAddress{IP: bytes.Clone(a.Address), Deadline: a.Deadline})
		}
		if len(live) > 0 {
			snap.Addresses[domain] = live
		}
	}
	for domain, alias := range r.aliases {
		if alias.Deadline.After(now) {
			snap.Aliases[domain] = cacheAlias{Alias: alias.Alias, Deadline: alias.Deadline}
		}
	}
	r.locker.RUnlock()

	f, err := os.CreateTemp(filepath.Dir(path), ".magitrickle-dns-cache-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := gob.NewEncoder(f).Encode(&snap); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// LoadFile restores non-expired DNS cache entries previously saved by SaveFile.
func (r *Records) LoadFile(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var snap cacheSnapshot
	if err := gob.NewDecoder(f).Decode(&snap); err != nil {
		return 0, err
	}

	now := r.now()
	loaded := 0
	r.locker.Lock()
	defer r.locker.Unlock()

	for domain, addrs := range snap.Addresses {
		domain = strings.ToLower(domain)
		for _, a := range addrs {
			if !a.Deadline.After(now) || (len(a.IP) != net.IPv4len && len(a.IP) != net.IPv6len) {
				continue
			}
			r.upsertAddressLocked(domain, a.IP, a.Deadline)
			loaded++
		}
	}
	for domain, alias := range snap.Aliases {
		domain = strings.ToLower(domain)
		target := strings.ToLower(alias.Alias)
		if !alias.Deadline.After(now) || domain == "" || target == "" || domain == target {
			continue
		}
		if old, ok := r.aliases[domain]; ok {
			if !alias.Deadline.After(old.Deadline) {
				continue
			}
			r.removeReverseAlias(old.Alias, domain)
		}
		r.aliases[domain] = &Alias{Alias: target, Deadline: alias.Deadline}
		r.reverseAliases[target] = append(r.reverseAliases[target], domain)
		loaded++
	}
	return loaded, nil
}

func (r *Records) upsertAddressLocked(domain string, ip net.IP, deadline time.Time) {
	for _, existing := range r.addresses[domain] {
		if bytes.Equal(existing.Address, ip) {
			if deadline.After(existing.Deadline) {
				existing.Deadline = deadline
			}
			return
		}
	}
	r.addresses[domain] = append(r.addresses[domain], &Address{
		Address:  ip,
		Deadline: deadline,
	})
}
