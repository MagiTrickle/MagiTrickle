package netfilterTools

import (
	"fmt"
	"sync"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Metrics of the routes in the routing table of every IPSetToLink. The device route wins while the interface is up;
// the blackhole route keeps traffic from leaking into the main table when it is not, and identifies the table as ours.
const (
	deviceRouteMetric    = 10
	blackholeRouteMetric = 20
)

// minPrefixLen is the shortest chain and ipset prefix accepted. The startup cleanup deletes everything that starts
// with the prefix, so an empty or very short one would take foreign chains and sets with it.
const minPrefixLen = 3

type nlHandle interface {
	RuleList(family int) ([]netlink.Rule, error)
	RuleAdd(rule *netlink.Rule) error
	RuleDel(rule *netlink.Rule) error
	RouteListFiltered(family int, filter *netlink.Route, filterMask uint64) ([]netlink.Route, error)
	RouteAdd(route *netlink.Route) error
	RouteDel(route *netlink.Route) error
	LinkByName(name string) (netlink.Link, error)
	IpsetCreate(name, typename string, options netlink.IpsetCreateOptions) error
	IpsetDestroy(name string) error
	IpsetDel(name string, entry *netlink.IPSetEntry) error
	IpsetList(name string) (*netlink.IPSetResult, error)
	IpsetListAll() ([]netlink.IPSetResult, error)
	IpsetSwap(from, to string) error
	Close()
}

type ipsetAdder interface {
	addSingle(setName string, ipAttrType uint16, ip []byte, cidr uint8, timeout uint32) error
	addBatch(setName string, ipAttrType uint16, entries []ipsetBatchEntry) error
	Close()
}

var defaultNetlinkHandle nlHandle = &netlink.Handle{}

type Helper struct {
	ChainPrefix string
	IpsetPrefix string
	IPTables4   *iptables.IPTables
	IPTables6   *iptables.IPTables

	StartIdx uint32

	// MaxElements overrides the ipset hash:net maxelem limit when non-zero.
	MaxElements uint32

	// FakeIP — адрес назначения меняется DNAT'ом уже после выбора маршрута (см. FakeNAT). Задаётся до создания маршрутов.
	FakeIP bool

	rawOut   [2]bool
	nlMu     sync.RWMutex
	nlHandle nlHandle
	ipsetNL  ipsetAdder
}

func New(chainPrefix, ipsetPrefix string, disableIPv4, disableIPv6 bool, startIdx uint32) (*Helper, error) {
	var ipt4, ipt6 *iptables.IPTables

	if !disableIPv4 {
		ipt4 = iptables.NewIPTables(iptables.NewRealIPTables())
	}

	if !disableIPv6 {
		ipt6 = iptables.NewIPTables(iptables.NewRealIP6Tables())
	}

	nh, err := newHelper(chainPrefix, ipsetPrefix, ipt4, ipt6, startIdx)
	if err != nil {
		return nil, err
	}
	nh.initRawOut()
	nh.initNetlink()
	return nh, nil
}

// HasRawOut reports whether the kernel exposes the Keenetic raw_out POSTROUTING table for proto.
func (nh *Helper) HasRawOut(proto iptables.Protocol) bool {
	if nh == nil {
		return false
	}
	return nh.rawOut[proto]
}

func (nh *Helper) hasAnyRawOut() bool {
	return nh != nil && (nh.rawOut[iptables.ProtocolIPv4] || nh.rawOut[iptables.ProtocolIPv6])
}

func (nh *Helper) initNetlink() {
	if h, err := netlink.NewHandle(unix.NETLINK_NETFILTER, unix.NETLINK_ROUTE); err == nil {
		_ = h.SetSocketTimeout(netlink.GetSocketTimeout())
		nh.nlHandle = h
	} else {
		log.Debug().Err(err).Msg("failed to open persistent netlink handle, falling back to per-call sockets")
	}
	if s, err := newIPSetNetlink(); err == nil {
		nh.ipsetNL = s
	} else {
		log.Debug().Err(err).Msg("failed to open persistent ipset netlink socket")
	}
}

// Close releases persistent netlink sockets held by the helper.
func (nh *Helper) Close() {
	if nh == nil {
		return
	}
	nh.nlMu.Lock()
	defer nh.nlMu.Unlock()
	if nh.nlHandle != nil {
		nh.nlHandle.Close()
		nh.nlHandle = nil
	}
	if nh.ipsetNL != nil {
		nh.ipsetNL.Close()
		nh.ipsetNL = nil
	}
}

// nl returns the netlink handle and a release func; Close waits until release is called. Do not call nl or ipsetSender
// again before release: a nested RLock deadlocks once Close is waiting for the lock.
func (nh *Helper) nl() (nlHandle, func()) {
	if nh == nil {
		return defaultNetlinkHandle, func() {}
	}
	nh.nlMu.RLock()
	if nh.nlHandle != nil {
		return nh.nlHandle, nh.nlMu.RUnlock
	}
	return defaultNetlinkHandle, nh.nlMu.RUnlock
}

// ipsetSender returns the persistent IPSET_CMD_ADD netlink sender; nil means a per-call socket.
func (nh *Helper) ipsetSender() (ipsetAdder, func()) {
	if nh == nil {
		return nil, func() {}
	}
	nh.nlMu.RLock()
	return nh.ipsetNL, nh.nlMu.RUnlock
}

func newHelper(chainPrefix, ipsetPrefix string, ipt4, ipt6 *iptables.IPTables, startIdx uint32) (*Helper, error) {
	if len(chainPrefix) < minPrefixLen {
		return nil, fmt.Errorf("chain prefix %q is too short: at least %d characters required", chainPrefix, minPrefixLen)
	}
	if len(ipsetPrefix) < minPrefixLen {
		return nil, fmt.Errorf("ipset prefix %q is too short: at least %d characters required", ipsetPrefix, minPrefixLen)
	}

	// Older kernels (e.g. Linux 3.4) or routers without ip6tables/ip6table_nat cannot run IPv6 rules.
	if ipt6 != nil {
		if err := ipt6.Probe("filter", "mangle", "nat"); err != nil {
			if ipt4 == nil {
				return nil, fmt.Errorf("ipv6 iptables unavailable and ipv4 is disabled: %w", err)
			}
			log.Warn().Err(err).Msg("IPv6 iptables unavailable, continuing without IPv6")
			ipt6 = nil
		}
	}

	return &Helper{
		ChainPrefix: chainPrefix,
		IpsetPrefix: ipsetPrefix,
		IPTables4:   ipt4,
		IPTables6:   ipt6,
		StartIdx:    startIdx,
	}, nil
}

// Enabled возвращает включённые семейства iptables.
func (nh *Helper) Enabled() []*iptables.IPTables {
	list := make([]*iptables.IPTables, 0, 2)
	for _, ipt := range []*iptables.IPTables{nh.IPTables4, nh.IPTables6} {
		if ipt != nil {
			list = append(list, ipt)
		}
	}
	return list
}
