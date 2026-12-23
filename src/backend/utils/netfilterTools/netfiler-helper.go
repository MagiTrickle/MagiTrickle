package netfilterTools

import (
	"fmt"
	"sync"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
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

var defaultNetlinkHandle = &netlink.Handle{}

type Helper struct {
	ChainPrefix string
	IpsetPrefix string
	IPTables4   *iptables.IPTables
	IPTables6   *iptables.IPTables

	StartIdx uint32

	// FakeIP — адрес назначения меняется DNAT'ом уже после выбора маршрута (см. FakeNAT). Задаётся до создания маршрутов.
	FakeIP bool

	nlMu      sync.RWMutex
	nlHandle  *netlink.Handle
	ipsetSock *nl.SocketHandle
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
	nh.initNetlink()
	return nh, nil
}

func (nh *Helper) initNetlink() {
	if h, err := netlink.NewHandle(unix.NETLINK_NETFILTER, unix.NETLINK_ROUTE); err == nil {
		_ = h.SetSocketTimeout(netlink.GetSocketTimeout())
		nh.nlHandle = h
	} else {
		log.Debug().Err(err).Msg("failed to open persistent netlink handle, falling back to per-call sockets")
	}
	// -1 == netns.None(): open in current network namespace without importing netns directly.
	if s, err := nl.GetNetlinkSocketAt(-1, -1, unix.NETLINK_NETFILTER); err == nil {
		_ = s.SetSendTimeout(&nl.SocketTimeoutTv)
		_ = s.SetReceiveTimeout(&nl.SocketTimeoutTv)
		nh.ipsetSock = &nl.SocketHandle{Socket: s}
	} else {
		log.Debug().Err(err).Msg("failed to open persistent ipset batch socket")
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
	if nh.ipsetSock != nil {
		nh.ipsetSock.Close()
		nh.ipsetSock = nil
	}
}

// nl returns the netlink handle and a release func; Close waits until release is called. Do not call nl or batchSock
// again before release: a nested RLock deadlocks once Close is waiting for the lock.
func (nh *Helper) nl() (*netlink.Handle, func()) {
	if nh == nil {
		return defaultNetlinkHandle, func() {}
	}
	nh.nlMu.RLock()
	if nh.nlHandle != nil {
		return nh.nlHandle, nh.nlMu.RUnlock
	}
	return defaultNetlinkHandle, nh.nlMu.RUnlock
}

// batchSock is like nl for the ipset batch socket; nil means a per-call socket.
func (nh *Helper) batchSock() (*nl.SocketHandle, func()) {
	if nh == nil {
		return nil, func() {}
	}
	nh.nlMu.RLock()
	return nh.ipsetSock, nh.nlMu.RUnlock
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
