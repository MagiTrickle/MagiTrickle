package netfilterTools

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// IPv4Subnet — запись ipset. CIDR 0 означает одиночный адрес (/32).
type IPv4Subnet struct {
	Address [4]byte
	CIDR    uint8
}

func (subnet IPv4Subnet) String() string {
	if subnet.CIDR == 0 {
		return fmt.Sprintf("%d.%d.%d.%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3])
	} else {
		return fmt.Sprintf("%d.%d.%d.%d/%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.CIDR)
	}
}

// hostCIDR приводит маску одиночного адреса к 0. Адрес без маски ядро
// хранит в hash:net как /32 (/128) и при чтении возвращает маску явно,
// поэтому без приведения прочитанный хост не совпал бы с записанным и был
// бы удалён сверкой как лишний.
func hostCIDR(cidr, hostBits uint8) uint8 {
	if cidr == hostBits {
		return 0
	}
	return cidr
}

// IPv6Subnet — запись ipset. CIDR 0 означает одиночный адрес (/128).
type IPv6Subnet struct {
	Address [16]byte
	CIDR    uint8
}

func (subnet IPv6Subnet) String() string {
	if subnet.CIDR == 0 {
		return fmt.Sprintf("%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.Address[4], subnet.Address[5], subnet.Address[6], subnet.Address[7], subnet.Address[8], subnet.Address[9], subnet.Address[10], subnet.Address[11], subnet.Address[12], subnet.Address[13], subnet.Address[14], subnet.Address[15])
	} else {
		return fmt.Sprintf("%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x/%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.Address[4], subnet.Address[5], subnet.Address[6], subnet.Address[7], subnet.Address[8], subnet.Address[9], subnet.Address[10], subnet.Address[11], subnet.Address[12], subnet.Address[13], subnet.Address[14], subnet.Address[15], subnet.CIDR)
	}
}

type IPSetTimeout *uint32

// IPv4Entry is a subnet with a timeout in seconds (0 = permanent) for batched DNS adds.
type IPv4Entry struct {
	Subnet  IPv4Subnet
	Timeout uint32
}

// IPv6Entry is a subnet with a timeout in seconds (0 = permanent) for batched DNS adds.
type IPv6Entry struct {
	Subnet  IPv6Subnet
	Timeout uint32
}

const (
	ipsetBatchSize       = 256
	ipsetPermanent       = math.MaxInt64
	ipsetRefreshInterval = int64(60)
	ipsetCachePruneAt    = 4096
	ipsetCacheHardMax    = 8192
	ipsetCachePruneStep  = ipsetCachePruneAt / 4
	defaultIPSetMaxElem  = 131072
	// Kernel hash:net full error (IPSET_ERR_HASH_FULL == IPSET_ERR_TYPE_SPECIFIC == 4352).
	ipsetErrHashFull = nl.IPSetError(nl.IPSET_ERR_TYPE_SPECIFIC)
)

var ipsetEpoch = time.Now()

type IPSet struct {
	enabled atomic.Bool
	locker  sync.Mutex

	nh        *Helper
	ipsetName string
	ipv4      bool
	ipv6      bool

	seen4 ipsetSeen[IPv4Subnet]
	seen6 ipsetSeen[IPv6Subnet]
	nowFn func() int64
}

type ipsetSeen[S comparable] struct {
	entries     map[S]int64
	nextPruneAt int
}

func (r *IPSet) nowSec() int64 {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return int64(time.Since(ipsetEpoch)/time.Second) + 1
}

func timeoutValue(timeout IPSetTimeout) uint32 {
	if timeout == nil {
		return 0
	}
	return *timeout
}

// isFresh reports whether subnet was recently added to this ipset with a
// timeout that still covers timeout, so an identical netlink add can be skipped.
// shortcut: external `ipset flush` won't be noticed until a cached entry ages past
// the refresh window (~60s for matching TTL, longer if cached TTL exceeds the new one,
// or until reload for permanent entries).
func (s *ipsetSeen[S]) isFresh(subnet S, timeout uint32, now int64) bool {
	prevExp, ok := s.entries[subnet]
	if !ok {
		return false
	}
	if timeout == 0 {
		return prevExp == ipsetPermanent
	}
	if prevExp == ipsetPermanent || prevExp <= now {
		return false
	}
	ttl := int64(timeout)
	window := min(ipsetRefreshInterval, ttl/2)
	if window <= 0 {
		return false
	}
	return prevExp-now > ttl-window
}

func (s *ipsetSeen[S]) record(subnet S, timeout uint32, now int64) {
	if s.entries == nil {
		s.entries = make(map[S]int64)
		s.nextPruneAt = ipsetCachePruneAt
	}
	if s.nextPruneAt < ipsetCachePruneAt {
		s.nextPruneAt = ipsetCachePruneAt
	}
	if len(s.entries) >= s.nextPruneAt {
		if _, exists := s.entries[subnet]; !exists {
			for k, exp := range s.entries {
				if exp != ipsetPermanent && exp <= now {
					delete(s.entries, k)
				}
			}
			if len(s.entries) >= ipsetCacheHardMax-ipsetCachePruneStep {
				clear(s.entries)
				s.nextPruneAt = ipsetCachePruneAt
			} else {
				// Space out scans so large permanent/fresh sets stay amortized O(1).
				s.nextPruneAt = min(ipsetCacheHardMax, max(ipsetCachePruneAt, len(s.entries)+ipsetCachePruneAt/2))
			}
		}
	}
	if timeout == 0 {
		s.entries[subnet] = ipsetPermanent
	} else {
		s.entries[subnet] = now + int64(timeout)
	}
}

func (s *ipsetSeen[S]) delete(subnet S) {
	delete(s.entries, subnet)
}

func (s *ipsetSeen[S]) reset() {
	s.entries = nil
	s.nextPruneAt = 0
}

func (r *IPSet) AddIPv4Subnet(subnet IPv4Subnet, timeout IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv4 {
		return nil
	}
	ttl := timeoutValue(timeout)
	now := r.nowSec()
	if r.seen4.isFresh(subnet, ttl, now) {
		return nil
	}
	if err := r.addIPv4SubnetLocked(subnet, timeout); err != nil {
		return err
	}
	r.seen4.record(subnet, ttl, now)
	return nil
}

func (r *IPSet) addIPv4SubnetLocked(subnet IPv4Subnet, timeout IPSetTimeout) error {
	if err := r.execIpsetSingleAdd(r.ipsetName+"_4", nl.IPSET_ATTR_IPADDR_IPV4, subnet.Address[:], subnet.CIDR, timeoutValue(timeout)); err != nil {
		if errors.Is(err, ipsetErrHashFull) {
			return fmt.Errorf("failed to add address (ipset %s_4 full, maxelem=%d): %w", r.ipsetName, r.maxElem(), err)
		}
		return fmt.Errorf("failed to add address: %w", err)
	}
	return nil
}

func (r *IPSet) AddIPv6Subnet(subnet IPv6Subnet, timeout IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv6 {
		return nil
	}
	ttl := timeoutValue(timeout)
	now := r.nowSec()
	if r.seen6.isFresh(subnet, ttl, now) {
		return nil
	}
	if err := r.addIPv6SubnetLocked(subnet, timeout); err != nil {
		return err
	}
	r.seen6.record(subnet, ttl, now)
	return nil
}

func (r *IPSet) addIPv6SubnetLocked(subnet IPv6Subnet, timeout IPSetTimeout) error {
	if err := r.execIpsetSingleAdd(r.ipsetName+"_6", nl.IPSET_ATTR_IPADDR_IPV6, subnet.Address[:], subnet.CIDR, timeoutValue(timeout)); err != nil {
		if errors.Is(err, ipsetErrHashFull) {
			return fmt.Errorf("failed to add address (ipset %s_6 full, maxelem=%d): %w", r.ipsetName, r.maxElem(), err)
		}
		return fmt.Errorf("failed to add address: %w", err)
	}
	return nil
}

// AddIPv4Batch adds multiple IPv4 entries in a single netlink round-trip after
// filtering entries already fresh in the kernel.
func (r *IPSet) AddIPv4Batch(entries []IPv4Entry) error {
	if len(entries) == 0 || !r.ipv4 {
		return nil
	}
	if len(entries) == 1 {
		ttl := entries[0].Timeout
		var t IPSetTimeout
		if ttl != 0 {
			t = &ttl
		}
		return r.AddIPv4Subnet(entries[0].Subnet, t)
	}
	return addEntriesBatch(r, "_4", nl.IPSET_ATTR_IPADDR_IPV4, entries, &r.seen4,
		func(e *IPv4Entry) (IPv4Subnet, []byte, uint8, uint32) {
			return e.Subnet, e.Subnet.Address[:], e.Subnet.CIDR, e.Timeout
		},
		r.execIpsetBatchAdd,
		r.addIPv4SubnetLocked,
	)
}

// AddIPv6Batch adds multiple IPv6 entries in a single netlink round-trip after
// filtering entries already fresh in the kernel.
func (r *IPSet) AddIPv6Batch(entries []IPv6Entry) error {
	if len(entries) == 0 || !r.ipv6 {
		return nil
	}
	if len(entries) == 1 {
		ttl := entries[0].Timeout
		var t IPSetTimeout
		if ttl != 0 {
			t = &ttl
		}
		return r.AddIPv6Subnet(entries[0].Subnet, t)
	}
	return addEntriesBatch(r, "_6", nl.IPSET_ATTR_IPADDR_IPV6, entries, &r.seen6,
		func(e *IPv6Entry) (IPv6Subnet, []byte, uint8, uint32) {
			return e.Subnet, e.Subnet.Address[:], e.Subnet.CIDR, e.Timeout
		},
		r.execIpsetBatchAdd,
		r.addIPv6SubnetLocked,
	)
}

func addEntriesBatch[E any, S interface {
	comparable
	fmt.Stringer
}](
	r *IPSet,
	suffix string,
	ipAttrType int,
	entries []E,
	seen *ipsetSeen[S],
	extract func(*E) (S, []byte, uint8, uint32),
	execBatch func(setName string, ipAttrType int, entries []ipsetBatchEntry) error,
	addOne func(S, IPSetTimeout) error,
) error {
	r.locker.Lock()
	defer r.locker.Unlock()
	if !r.enabled.Load() {
		return nil
	}

	now := r.nowSec()
	var pendingArr [8]S
	var ttlArr [8]uint32
	var encArr [8]ipsetBatchEntry
	pending := pendingArr[:0]
	ttls := ttlArr[:0]
	encoded := encArr[:0]

	var failed int
	var first error
	flush := func() {
		if len(pending) == 0 {
			return
		}
		if len(pending) == 1 {
			var t IPSetTimeout
			if ttls[0] != 0 {
				v := ttls[0]
				t = &v
			}
			if err := addOne(pending[0], t); err != nil {
				if failed == 0 {
					first = fmt.Errorf("failed to add %s: %w", pending[0], err)
				}
				failed++
				return
			}
			seen.record(pending[0], ttls[0], now)
			return
		}
		if err := execBatch(r.ipsetName+suffix, ipAttrType, encoded); err != nil {
			log.Debug().Err(err).Int("count", len(pending)).Str("set", r.ipsetName+suffix).Msg("ipset batch add failed, falling back to per-entry")
			for i, subnet := range pending {
				var t IPSetTimeout
				if ttls[i] != 0 {
					v := ttls[i]
					t = &v
				}
				if addErr := addOne(subnet, t); addErr != nil {
					if failed == 0 {
						first = fmt.Errorf("failed to add %s: %w", subnet, addErr)
					}
					failed++
					continue
				}
				seen.record(subnet, ttls[i], now)
			}
			return
		}
		for i, subnet := range pending {
			seen.record(subnet, ttls[i], now)
		}
	}

	for i := range entries {
		subnet, ip, cidr, ttl := extract(&entries[i])
		if seen.isFresh(subnet, ttl, now) {
			continue
		}
		pending = append(pending, subnet)
		ttls = append(ttls, ttl)
		encoded = append(encoded, ipsetBatchEntry{ip: ip, cidr: cidr, timeout: ttl})
		if len(pending) == ipsetBatchSize {
			flush()
			pending, ttls, encoded = pending[:0], ttls[:0], encoded[:0]
		}
	}
	flush()
	if failed > 1 {
		return fmt.Errorf("%w (and %d more)", first, failed-1)
	}
	return first
}

type ipsetBatchEntry struct {
	ip      []byte
	cidr    uint8
	timeout uint32
}

func (r *IPSet) execIpsetSingleAdd(setName string, ipAttrType uint16, ip []byte, cidr uint8, timeout uint32) error {
	sender, release := r.nh.ipsetSender()
	defer release()
	if sender == nil {
		tmp, err := newIPSetNetlink()
		if err != nil {
			return err
		}
		defer tmp.Close()
		return tmp.addSingle(setName, ipAttrType, ip, cidr, timeout)
	}
	return sender.addSingle(setName, ipAttrType, ip, cidr, timeout)
}

func (r *IPSet) execIpsetBatchAdd(setName string, ipAttrType int, entries []ipsetBatchEntry) error {
	sender, release := r.nh.ipsetSender()
	defer release()
	if sender == nil {
		tmp, err := newIPSetNetlink()
		if err != nil {
			return err
		}
		defer tmp.Close()
		return tmp.addBatch(setName, uint16(ipAttrType), entries)
	}
	return sender.addBatch(setName, uint16(ipAttrType), entries)
}

// AddIPv4Subnets adds IPv4 entries in IPSET_ATTR_ADT batches, falling back
// to per-entry adds on any batch error so valid entries still get installed.
func (r *IPSet) AddIPv4Subnets(want map[IPv4Subnet]IPSetTimeout) error {
	if !r.ipv4 {
		return nil
	}
	return addSubnetsBatch(r, "_4", nl.IPSET_ATTR_IPADDR_IPV4, want, &r.seen4,
		func(s *IPv4Subnet) ([]byte, uint8) { return s.Address[:], s.CIDR },
		r.execIpsetBatchAdd,
		r.addIPv4SubnetLocked,
	)
}

// AddIPv6Subnets adds IPv6 entries in IPSET_ATTR_ADT batches, falling back
// to per-entry adds on any batch error so valid entries still get installed.
func (r *IPSet) AddIPv6Subnets(want map[IPv6Subnet]IPSetTimeout) error {
	if !r.ipv6 {
		return nil
	}
	return addSubnetsBatch(r, "_6", nl.IPSET_ATTR_IPADDR_IPV6, want, &r.seen6,
		func(s *IPv6Subnet) ([]byte, uint8) { return s.Address[:], s.CIDR },
		r.execIpsetBatchAdd,
		r.addIPv6SubnetLocked,
	)
}

func addSubnetsBatch[S interface {
	comparable
	fmt.Stringer
}](
	r *IPSet,
	suffix string,
	ipAttrType int,
	want map[S]IPSetTimeout,
	seen *ipsetSeen[S],
	extract func(*S) ([]byte, uint8),
	execBatch func(setName string, ipAttrType int, entries []ipsetBatchEntry) error,
	addOne func(S, IPSetTimeout) error,
) error {
	if len(want) == 0 || !r.enabled.Load() {
		return nil
	}
	size := min(len(want), ipsetBatchSize)
	batch := make([]S, 0, size)
	ttls := make([]IPSetTimeout, 0, size)
	encoded := make([]ipsetBatchEntry, 0, size)

	var failed int
	var first error
	flush := func() {
		if len(batch) == 0 {
			return
		}
		r.locker.Lock()
		defer r.locker.Unlock()
		if !r.enabled.Load() {
			return
		}
		now := r.nowSec()
		if err := execBatch(r.ipsetName+suffix, ipAttrType, encoded); err != nil {
			log.Debug().Err(err).Int("count", len(batch)).Str("set", r.ipsetName+suffix).Msg("ipset batch add failed, falling back to per-entry")
			for i, subnet := range batch {
				if addErr := addOne(subnet, ttls[i]); addErr != nil {
					log.Error().Err(addErr).Str("subnet", subnet.String()).Msg("failed to add subnet")
					if failed == 0 {
						first = fmt.Errorf("failed to add %s: %w", subnet, addErr)
					}
					failed++
					continue
				}
				if seen != nil {
					seen.record(subnet, encoded[i].timeout, now)
				}
			}
			return
		}
		if seen != nil {
			for i, subnet := range batch {
				seen.record(subnet, encoded[i].timeout, now)
			}
		}
	}

	for subnet, ttl := range want {
		t := uint32(0)
		if ttl != nil {
			t = *ttl
		}
		batch = append(batch, subnet)
		ttls = append(ttls, ttl)
		ip, cidr := extract(&batch[len(batch)-1])
		encoded = append(encoded, ipsetBatchEntry{ip: ip, cidr: cidr, timeout: t})
		if len(batch) == ipsetBatchSize {
			flush()
			batch, ttls, encoded = batch[:0], ttls[:0], encoded[:0]
		}
	}
	flush()
	if failed > 1 {
		return fmt.Errorf("%w (and %d more)", first, failed-1)
	}
	return first
}

func (r *IPSet) DelIPv4Subnet(subnet IPv4Subnet) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv4 {
		return nil
	}

	nlh, release := r.nh.nl()
	defer release()
	err := nlh.IpsetDel(r.ipsetName+"_4", &netlink.IPSetEntry{
		IP:   subnet.Address[:],
		CIDR: subnet.CIDR,
	})
	if err != nil && !errors.Is(err, nl.IPSetError(nl.IPSET_ERR_EXIST)) {
		return fmt.Errorf("failed to delete address: %w", err)
	}
	r.seen4.delete(subnet)

	return nil
}

func (r *IPSet) DelIPv6Subnet(subnet IPv6Subnet) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv6 {
		return nil
	}

	nlh, release := r.nh.nl()
	defer release()
	err := nlh.IpsetDel(r.ipsetName+"_6", &netlink.IPSetEntry{
		IP:   subnet.Address[:],
		CIDR: subnet.CIDR,
	})
	if err != nil && !errors.Is(err, nl.IPSetError(nl.IPSET_ERR_EXIST)) {
		return fmt.Errorf("failed to delete address: %w", err)
	}
	r.seen6.delete(subnet)

	return nil
}

func (r *IPSet) ListIPv4Subnets() (map[IPv4Subnet]IPSetTimeout, error) {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv4 {
		return nil, nil
	}

	addresses := make(map[IPv4Subnet]IPSetTimeout)

	nlh, release := r.nh.nl()
	defer release()
	list, err := nlh.IpsetList(r.ipsetName + "_4")
	if err != nil {
		return nil, err
	}
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv4len {
			continue
		}
		subnet := IPv4Subnet{
			Address: [4]byte(entry.IP),
			CIDR:    hostCIDR(entry.CIDR, 32),
		}
		if entry.Timeout != nil && *entry.Timeout == 0 {
			addresses[subnet] = nil
		} else {
			addresses[subnet] = entry.Timeout
		}
	}

	return addresses, nil
}

func (r *IPSet) ListIPv6Subnets() (map[IPv6Subnet]IPSetTimeout, error) {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv6 {
		return nil, nil
	}

	addresses := make(map[IPv6Subnet]IPSetTimeout)

	nlh, release := r.nh.nl()
	defer release()
	list, err := nlh.IpsetList(r.ipsetName + "_6")
	if err != nil {
		return nil, err
	}
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv6len {
			continue
		}
		subnet := IPv6Subnet{
			Address: [16]byte(entry.IP),
			CIDR:    hostCIDR(entry.CIDR, 128),
		}
		if entry.Timeout != nil && *entry.Timeout == 0 {
			addresses[subnet] = nil
		} else {
			addresses[subnet] = entry.Timeout
		}
	}

	return addresses, nil
}

func (r *IPSet) maxElem() uint32 {
	if r.nh != nil && r.nh.MaxElements > 0 {
		return r.nh.MaxElements
	}
	return defaultIPSetMaxElem
}

func (r *IPSet) ipsetCreate() error {
	nlh, release := r.nh.nl()
	defer release()
	maxElem := r.maxElem()
	if r.ipv4 {
		err := nlh.IpsetCreate(r.ipsetName+"_4", "hash:net", netlink.IpsetCreateOptions{
			Timeout:     func(i uint32) *uint32 { return &i }(300),
			Family:      unix.AF_INET,
			MaxElements: maxElem,
		})
		if err != nil {
			return fmt.Errorf("failed to create ipset: %w", err)
		}
	}

	if r.ipv6 {
		err := nlh.IpsetCreate(r.ipsetName+"_6", "hash:net", netlink.IpsetCreateOptions{
			Timeout:     func(i uint32) *uint32 { return &i }(300),
			Family:      unix.AF_INET6,
			MaxElements: maxElem,
		})
		if err != nil {
			return fmt.Errorf("failed to create ipset: %w", err)
		}
	}

	return nil
}

func (r *IPSet) ipsetDestroy() error {
	nlh, release := r.nh.nl()
	defer release()
	var errs []error
	if r.ipv4 {
		err := nlh.IpsetDestroy(r.ipsetName + "_4")
		if err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	if r.ipv6 {
		err := nlh.IpsetDestroy(r.ipsetName + "_6")
		if err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	if errs != nil {
		return fmt.Errorf("failed to destroy ipsets: %w", errors.Join(errs...))
	}
	return nil
}

func (r *IPSet) enable() error {
	if !r.enabled.CompareAndSwap(false, true) {
		return nil
	}
	r.seen4.reset()
	r.seen6.reset()

	err := r.ipsetDestroy()
	if err != nil {
		return err
	}

	err = r.ipsetCreate()
	if err != nil {
		return err
	}

	return nil
}

func (r *IPSet) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	err := r.enable()
	if err != nil {
		r.disable()
	}

	return err
}

func (r *IPSet) disable() error {
	if !r.enabled.Load() {
		return nil
	}
	defer r.enabled.Store(false)
	r.seen4.reset()
	r.seen6.reset()

	return r.ipsetDestroy()
}

func (r *IPSet) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

// Name возвращает имя набора без суффикса семейства (_4, _6).
func (r *IPSet) Name() string {
	r.locker.Lock()
	defer r.locker.Unlock()
	return r.ipsetName
}

// Swap атомарно обменивает наборы r и other в ядре: правила iptables,
// ссылающиеся на имя r, сразу видят содержимое other, и наоборот. Имена в
// объектах тоже обмениваются, так что каждый объект продолжает указывать
// на своё содержимое. Семейства обмениваются по очереди; если второе не
// удалось, первое возвращается назад.
func (r *IPSet) Swap(other *IPSet) error {
	r.locker.Lock()
	defer r.locker.Unlock()
	other.locker.Lock()
	defer other.locker.Unlock()

	if !r.enabled.Load() || !other.enabled.Load() {
		return errors.New("failed to swap ipsets: both must be enabled")
	}
	if r.ipv4 != other.ipv4 || r.ipv6 != other.ipv6 {
		return errors.New("failed to swap ipsets: mismatched IP families")
	}
	nlh, release := r.nh.nl()
	defer release()
	if r.ipv4 {
		if err := nlh.IpsetSwap(r.ipsetName+"_4", other.ipsetName+"_4"); err != nil {
			return fmt.Errorf("failed to swap ipv4 ipsets: %w", err)
		}
	}
	if r.ipv6 {
		if err := nlh.IpsetSwap(r.ipsetName+"_6", other.ipsetName+"_6"); err != nil {
			if r.ipv4 {
				if backErr := nlh.IpsetSwap(r.ipsetName+"_4", other.ipsetName+"_4"); backErr != nil {
					err = errors.Join(err, fmt.Errorf("failed to swap ipv4 ipsets back: %w", backErr))
				}
			}
			return fmt.Errorf("failed to swap ipv6 ipsets: %w", err)
		}
	}
	r.ipsetName, other.ipsetName = other.ipsetName, r.ipsetName
	return nil
}

func (nh *Helper) IPSet(name string) *IPSet {
	return &IPSet{
		nh:        nh,
		ipsetName: nh.IpsetPrefix + name,
		ipv4:      nh.IPTables4 != nil,
		ipv6:      nh.IPTables6 != nil,
	}
}

// ownIPSetName — имена наборов, которые создаёт приложение, без префикса:
// <id>-<слот>_<семейство>, а также старые форматы без слота и с "sub-".
var ownIPSetName = regexp.MustCompile(`^(sub-)?[0-9a-f]{8}(-[01])?_[46]$`)

// isOwnIPSet сообщает, что набор name создан приложением с префиксом prefix.
func isOwnIPSet(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	return ok && ownIPSetName.MatchString(rest)
}

// CleanIPSets удаляет ipset'ы приложения: с его префиксом и именем в его
// формате, чтобы не задеть чужие наборы с похожим префиксом. Вызывается при
// старте после CleanIPTables (ipset, на который ссылается правило iptables,
// удалить нельзя), чтобы не копились наборы, оставшиеся после аварийного
// завершения, — в том числе в старых форматах имён.
func (nh *Helper) CleanIPSets() error {
	if nh.IpsetPrefix == "" {
		return errors.New("ipset prefix is empty, refusing to destroy every ipset")
	}
	nlh, release := nh.nl()
	defer release()
	sets, err := nlh.IpsetListAll()
	if err != nil {
		return fmt.Errorf("failed to list ipsets: %w", err)
	}
	var errs []error
	for _, set := range sets {
		if !isOwnIPSet(set.SetName, nh.IpsetPrefix) {
			continue
		}
		if err := nlh.IpsetDestroy(set.SetName); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("failed to destroy ipset %s: %w", set.SetName, err))
		}
	}
	return errors.Join(errs...)
}
