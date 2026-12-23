package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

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

var zeroTimeout = IPSetTimeout(new(uint32))

const ipsetBatchSize = 256

type IPSet struct {
	enabled atomic.Bool
	locker  sync.Mutex

	nh        *Helper
	ipsetName string
	ipv4      bool
	ipv6      bool
}

func (r *IPSet) AddIPv4Subnet(subnet IPv4Subnet, timeout IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || !r.ipv4 {
		return nil
	}
	return r.addIPv4SubnetLocked(subnet, timeout)
}

func (r *IPSet) addIPv4SubnetLocked(subnet IPv4Subnet, timeout IPSetTimeout) error {
	if timeout == nil {
		timeout = zeroTimeout
	}

	nlh, release := r.nh.nl()
	defer release()
	err := nlh.IpsetAdd(r.ipsetName+"_4", &netlink.IPSetEntry{
		IP:      subnet.Address[:],
		CIDR:    subnet.CIDR,
		Timeout: timeout,
		Replace: true,
	})
	if err != nil {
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
	return r.addIPv6SubnetLocked(subnet, timeout)
}

func (r *IPSet) addIPv6SubnetLocked(subnet IPv6Subnet, timeout IPSetTimeout) error {
	if timeout == nil {
		timeout = zeroTimeout
	}

	nlh, release := r.nh.nl()
	defer release()
	err := nlh.IpsetAdd(r.ipsetName+"_6", &netlink.IPSetEntry{
		IP:      subnet.Address[:],
		CIDR:    subnet.CIDR,
		Timeout: timeout,
		Replace: true,
	})
	if err != nil {
		return fmt.Errorf("failed to add address: %w", err)
	}

	return nil
}

type ipsetBatchEntry struct {
	ip      []byte
	cidr    uint8
	timeout uint32
}

// buildIpsetBatchAddRequest builds a single IPSET_CMD_ADD netlink message using
// IPSET_ATTR_ADT so up to ipsetBatchSize entries are added in one kernel round-trip.
func buildIpsetBatchAddRequest(setName string, ipAttrType int, entries []ipsetBatchEntry, sock *nl.SocketHandle) *nl.NetlinkRequest {
	req := nl.NewNetlinkRequest(nl.IPSET_CMD_ADD|(unix.NFNL_SUBSYS_IPSET<<8), nl.GetIpsetFlags(nl.IPSET_CMD_ADD))
	if sock != nil {
		req.Sockets = map[int]*nl.SocketHandle{unix.NETLINK_NETFILTER: sock}
	}
	req.AddData(&nl.Nfgenmsg{
		NfgenFamily: uint8(unix.AF_NETLINK),
		Version:     nl.NFNETLINK_V0,
		ResId:       0,
	})
	req.AddData(nl.NewRtAttr(nl.IPSET_ATTR_PROTOCOL, nl.Uint8Attr(nl.IPSET_PROTOCOL)))
	req.AddData(nl.NewRtAttr(nl.IPSET_ATTR_SETNAME, nl.ZeroTerminated(setName)))
	req.AddData(&nl.Uint32Attribute{Type: nl.IPSET_ATTR_LINENO | nl.NLA_F_NET_BYTEORDER, Value: 1})

	adt := nl.NewRtAttr(nl.IPSET_ATTR_ADT|int(nl.NLA_F_NESTED), nil)
	for i, e := range entries {
		data := nl.NewRtAttr(nl.IPSET_ATTR_DATA|int(nl.NLA_F_NESTED), nil)
		data.AddChild(&nl.Uint32Attribute{Type: nl.IPSET_ATTR_TIMEOUT | nl.NLA_F_NET_BYTEORDER, Value: e.timeout})
		ipAttr := nl.NewRtAttr(ipAttrType|int(nl.NLA_F_NET_BYTEORDER), e.ip)
		data.AddChild(nl.NewRtAttr(nl.IPSET_ATTR_IP|int(nl.NLA_F_NESTED), ipAttr.Serialize()))
		if e.cidr != 0 {
			data.AddChild(nl.NewRtAttr(nl.IPSET_ATTR_CIDR, nl.Uint8Attr(e.cidr)))
		}
		data.AddChild(&nl.Uint32Attribute{Type: nl.IPSET_ATTR_LINENO | nl.NLA_F_NET_BYTEORDER, Value: uint32(i + 1)})
		adt.AddChild(data)
	}
	req.AddData(adt)
	return req
}

func (r *IPSet) execIpsetBatchAdd(setName string, ipAttrType int, entries []ipsetBatchEntry) error {
	sock, release := r.nh.batchSock()
	defer release()
	req := buildIpsetBatchAddRequest(setName, ipAttrType, entries, sock)
	_, err := req.Execute(unix.NETLINK_NETFILTER, 0)
	if err != nil {
		if errno, ok := err.(syscall.Errno); ok && int(errno) >= nl.IPSET_ERR_PRIVATE {
			return nl.IPSetError(uintptr(errno))
		}
	}
	return err
}

// AddIPv4Subnets adds IPv4 entries in IPSET_ATTR_ADT batches, falling back
// to per-entry adds on any batch error so valid entries still get installed.
func (r *IPSet) AddIPv4Subnets(want map[IPv4Subnet]IPSetTimeout) error {
	if !r.ipv4 {
		return nil
	}
	return addSubnetsBatch(r, "_4", nl.IPSET_ATTR_IPADDR_IPV4, want,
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
	return addSubnetsBatch(r, "_6", nl.IPSET_ATTR_IPADDR_IPV6, want,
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
		if err := execBatch(r.ipsetName+suffix, ipAttrType, encoded); err != nil {
			log.Debug().Err(err).Int("count", len(batch)).Str("set", r.ipsetName+suffix).Msg("ipset batch add failed, falling back to per-entry")
			for i, subnet := range batch {
				if addErr := addOne(subnet, ttls[i]); addErr != nil {
					log.Error().Err(addErr).Str("subnet", subnet.String()).Msg("failed to add subnet")
					if failed == 0 {
						first = fmt.Errorf("failed to add %s: %w", subnet, addErr)
					}
					failed++
				}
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

func (r *IPSet) ipsetCreate() error {
	nlh, release := r.nh.nl()
	defer release()
	if r.ipv4 {
		err := nlh.IpsetCreate(r.ipsetName+"_4", "hash:net", netlink.IpsetCreateOptions{
			Timeout: func(i uint32) *uint32 { return &i }(300),
			Family:  unix.AF_INET,
		})
		if err != nil {
			return fmt.Errorf("failed to create ipset: %w", err)
		}
	}

	if r.ipv6 {
		err := nlh.IpsetCreate(r.ipsetName+"_6", "hash:net", netlink.IpsetCreateOptions{
			Timeout: func(i uint32) *uint32 { return &i }(300),
			Family:  unix.AF_INET6,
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
