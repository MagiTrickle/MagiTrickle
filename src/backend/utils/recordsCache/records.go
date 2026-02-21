package recordsCache

import (
	"bytes"
	"context"
	"net"
	"sync"
	"time"
)

type Address struct {
	Address  net.IP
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

	maxDomains            uint32
	maxAddressesPerDomain uint32
	maxAliasDepth         uint32
}

func (r *Records) canAddDomainLocked(domainName string) bool {
	if r.maxDomains == 0 {
		return true
	}

	if _, exists := r.addresses[domainName]; exists {
		return true
	}
	if _, exists := r.aliases[domainName]; exists {
		return true
	}

	var uniqueDomains uint32 = uint32(len(r.addresses))
	for domain := range r.aliases {
		if _, exists := r.addresses[domain]; !exists {
			uniqueDomains++
		}
	}

	return uniqueDomains < r.maxDomains
}

func (r *Records) AddAlias(domainName, alias string, ttl uint32) {
	if domainName == alias {
		return
	}

	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.canAddDomainLocked(domainName) {
		return
	}

	deadline := time.Now().Add(time.Duration(ttl) * time.Second)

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
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.canAddDomainLocked(domainName) {
		return
	}

	addr = append(net.IP(nil), addr...)
	deadline := time.Now().Add(time.Duration(ttl) * time.Second)

	addresses := r.addresses[domainName]
	for _, aRecord := range addresses {
		if bytes.Equal(aRecord.Address, addr) {
			aRecord.Deadline = deadline
			return
		}
	}

	if r.maxAddressesPerDomain > 0 && uint32(len(addresses)) >= r.maxAddressesPerDomain {
		return
	}

	r.addresses[domainName] = append(addresses, &Address{
		Address:  addr,
		Deadline: deadline,
	})
}

// GetAliases возвращает все домены, которые ссылаются на данный (прямо или транзитивно)
func (r *Records) GetAliases(domainName string) []string {
	r.locker.RLock()
	defer r.locker.RUnlock()

	type queueItem struct {
		domain string
		depth  uint32
	}

	result := []string{domainName}
	queue := []queueItem{{domain: domainName, depth: 0}}
	seen := make(map[string]struct{})
	seen[domainName] = struct{}{}

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if r.maxAliasDepth > 0 && current.depth >= r.maxAliasDepth {
			continue
		}

		for _, pointing := range r.reverseAliases[current.domain] {
			if _, ok := seen[pointing]; ok {
				continue
			}
			seen[pointing] = struct{}{}
			result = append(result, pointing)
			queue = append(queue, queueItem{
				domain: pointing,
				depth:  current.depth + 1,
			})
		}
	}

	return result
}

func (r *Records) GetAddresses(domainName string) []*Address {
	r.locker.RLock()
	defer r.locker.RUnlock()

	now := time.Now()
	seen := make(map[string]struct{})
	seen[domainName] = struct{}{}
	var depth uint32

	for {
		if addresses, ok := r.addresses[domainName]; ok && len(addresses) > 0 {
			// Фильтруем просроченные адреса (только чтение, без удаления)
			var valid []*Address
			for _, addr := range addresses {
				if !now.After(addr.Deadline) {
					valid = append(valid, &Address{
						Address:  append(net.IP(nil), addr.Address...),
						Deadline: addr.Deadline,
					})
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

		if r.maxAliasDepth > 0 && depth >= r.maxAliasDepth {
			return nil
		}

		// Защита от циклов
		if _, ok := seen[alias.Alias]; ok {
			return nil
		}
		seen[alias.Alias] = struct{}{}
		domainName = alias.Alias
		depth++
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

	now := time.Now()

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
	return NewWithLimits(0, 0, 0)
}

func NewWithLimits(maxDomains, maxAddressesPerDomain, maxAliasDepth uint32) *Records {
	return &Records{
		addresses:             make(map[string][]*Address),
		aliases:               make(map[string]*Alias),
		reverseAliases:        make(map[string][]string),
		maxDomains:            maxDomains,
		maxAddressesPerDomain: maxAddressesPerDomain,
		maxAliasDepth:         maxAliasDepth,
	}
}
