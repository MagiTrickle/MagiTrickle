package netfilterTools

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/coreos/go-iptables/iptables"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"magitrickle/utils/intID"
)

type Helper struct {
	ChainPrefix string
	IpsetPrefix string
	IPTables4   *iptables.IPTables
	IPTables6   *iptables.IPTables

	StartIdx uint32

	markAllocMu    sync.Mutex
	nextMarkTable  uint32
	markScanCached bool

	linkMu   sync.Mutex
	linkByIf map[string]*IPSetToLink

	ipsetMu   sync.Mutex
	ipsetByIf map[string]*CombinedIPSet
}

func New(chainPrefix, ipsetPrefix string, disableIPv4, disableIPv6 bool, startIdx uint32) (*Helper, error) {
	var err error
	var ipt4, ipt6 *iptables.IPTables

	if !disableIPv4 {
		ipt4, err = iptables.New(iptables.IPFamily(iptables.ProtocolIPv4))
		if err != nil {
			return nil, fmt.Errorf("iptables init fail: %w", err)
		}
	}

	if !disableIPv6 {
		ipt6, err = iptables.New(iptables.IPFamily(iptables.ProtocolIPv6))
		if err != nil {
			return nil, fmt.Errorf("ip6tables init fail: %w", err)
		}
	}

	return &Helper{
		ChainPrefix: chainPrefix,
		IpsetPrefix: ipsetPrefix,
		IPTables4:   ipt4,
		IPTables6:   ipt6,
		StartIdx:    startIdx,
		nextMarkTable: func(idx uint32) uint32 {
			return idx
		}(startIdx),
		linkByIf:  make(map[string]*IPSetToLink),
		ipsetByIf: make(map[string]*CombinedIPSet),
	}, nil
}

func applyRestore(proto iptables.Protocol, script string) error {
	if script == "" {
		return nil
	}
	binary := "iptables-restore"
	if proto == iptables.ProtocolIPv6 {
		binary = "ip6tables-restore"
	}
	cmd := exec.Command(binary, "-w", "--noflush")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s failed: %w, output: %s", binary, err, string(out))
	}
	return nil
}

func (nh *Helper) initMarkCursor() error {
	nh.markAllocMu.Lock()
	defer nh.markAllocMu.Unlock()
	if nh.markScanCached {
		return nil
	}

	markMap := make(map[uint32]struct{})
	tableMap := map[int]struct{}{0: {}, 253: {}, 254: {}, 255: {}}

	rules, err := netlink.RuleList(nl.FAMILY_ALL)
	if err != nil {
		return fmt.Errorf("error while getting rules: %w", err)
	}
	for _, rule := range rules {
		markMap[rule.Mark] = struct{}{}
		tableMap[rule.Table] = struct{}{}
	}

	routes, err := netlink.RouteListFiltered(nl.FAMILY_ALL, &netlink.Route{}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return fmt.Errorf("error while getting routes: %w", err)
	}
	for _, route := range routes {
		tableMap[route.Table] = struct{}{}
	}

	var idx uint32
	for idx = nh.StartIdx; idx < 0x7ffffffe; idx++ {
		_, tableUsed := tableMap[int(idx)]
		_, markUsed := markMap[idx]
		if !tableUsed && !markUsed {
			break
		}
	}

	nh.nextMarkTable = idx
	nh.markScanCached = true
	return nil
}

func (nh *Helper) NextMarkAndTable() (uint32, error) {
	if err := nh.initMarkCursor(); err != nil {
		return 0, err
	}

	nh.markAllocMu.Lock()
	defer nh.markAllocMu.Unlock()

	idx := nh.nextMarkTable
	nh.nextMarkTable++
	return idx, nil
}

func (nh *Helper) SharedIPSetToLink(ifaceName string) *IPSetToLink {
	nh.linkMu.Lock()
	defer nh.linkMu.Unlock()

	if l, ok := nh.linkByIf[ifaceName]; ok {
		return l
	}
	link := &IPSetToLink{
		nh:        nh,
		chainName: nh.ChainPrefix + ifaceName,
		ifaceName: ifaceName,
		ipsets:    make(map[string]*IPSet),
		ipsetRefs: make(map[string]int),
	}
	nh.linkByIf[ifaceName] = link
	return link
}

type groupSubnets struct {
	v4 map[IPv4Subnet]IPSetTimeout
	v6 map[IPv6Subnet]IPSetTimeout
}

type CombinedIPSet struct {
	ipset  *IPSet
	groups map[intID.ID]*groupSubnets
	locker sync.Mutex
}

func NewCombinedIPSet(ipset *IPSet) *CombinedIPSet {
	return &CombinedIPSet{
		ipset:  ipset,
		groups: make(map[intID.ID]*groupSubnets),
	}
}

func (c *CombinedIPSet) ensureGroup(id intID.ID) *groupSubnets {
	if gs, ok := c.groups[id]; ok {
		return gs
	}
	gs := &groupSubnets{
		v4: make(map[IPv4Subnet]IPSetTimeout),
		v6: make(map[IPv6Subnet]IPSetTimeout),
	}
	c.groups[id] = gs
	return gs
}

func mergeIPv4(groups map[intID.ID]*groupSubnets) map[IPv4Subnet]IPSetTimeout {
	merged := make(map[IPv4Subnet]IPSetTimeout)
	for _, g := range groups {
		for subnet, ttl := range g.v4 {
			if ttl == nil {
				merged[subnet] = nil
				continue
			}
			if existing, ok := merged[subnet]; !ok || existing == nil || *ttl > *existing {
				merged[subnet] = ttl
			}
		}
	}
	return merged
}

func mergeIPv6(groups map[intID.ID]*groupSubnets) map[IPv6Subnet]IPSetTimeout {
	merged := make(map[IPv6Subnet]IPSetTimeout)
	for _, g := range groups {
		for subnet, ttl := range g.v6 {
			if ttl == nil {
				merged[subnet] = nil
				continue
			}
			if existing, ok := merged[subnet]; !ok || existing == nil || *ttl > *existing {
				merged[subnet] = ttl
			}
		}
	}
	return merged
}

func (c *CombinedIPSet) applyUnionLocked() error {
	mergedV4 := mergeIPv4(c.groups)
	mergedV6 := mergeIPv6(c.groups)

	if err := c.ipset.ReplaceIPv4Subnets(mergedV4); err != nil {
		return err
	}
	if err := c.ipset.ReplaceIPv6Subnets(mergedV6); err != nil {
		return err
	}
	return nil
}

func (c *CombinedIPSet) UpdateGroup(id intID.ID, v4 map[IPv4Subnet]IPSetTimeout, v6 map[IPv6Subnet]IPSetTimeout) error {
	c.locker.Lock()
	defer c.locker.Unlock()

	gs := c.ensureGroup(id)
	gs.v4 = v4
	gs.v6 = v6
	return c.applyUnionLocked()
}

func (c *CombinedIPSet) RemoveGroup(id intID.ID) error {
	c.locker.Lock()
	defer c.locker.Unlock()

	delete(c.groups, id)
	return c.applyUnionLocked()
}

func (c *CombinedIPSet) AddIPv4(id intID.ID, subnet IPv4Subnet, ttl IPSetTimeout) error {
	c.locker.Lock()
	defer c.locker.Unlock()

	gs := c.ensureGroup(id)
	if old, ok := gs.v4[subnet]; ok {
		if old == nil || (ttl != nil && old != nil && *ttl <= *old) {
			return nil
		}
	}
	gs.v4[subnet] = ttl
	return c.applyUnionLocked()
}

func (c *CombinedIPSet) AddIPv6(id intID.ID, subnet IPv6Subnet, ttl IPSetTimeout) error {
	c.locker.Lock()
	defer c.locker.Unlock()

	gs := c.ensureGroup(id)
	if old, ok := gs.v6[subnet]; ok {
		if old == nil || (ttl != nil && old != nil && *ttl <= *old) {
			return nil
		}
	}
	gs.v6[subnet] = ttl
	return c.applyUnionLocked()
}

func (c *CombinedIPSet) Enable() error {
	return c.ipset.Enable()
}

func (c *CombinedIPSet) Disable() error {
	return c.ipset.Disable()
}

func (c *CombinedIPSet) IPSet() *IPSet {
	return c.ipset
}

func copyIPv4(in map[IPv4Subnet]IPSetTimeout) map[IPv4Subnet]IPSetTimeout {
	out := make(map[IPv4Subnet]IPSetTimeout, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyIPv6(in map[IPv6Subnet]IPSetTimeout) map[IPv6Subnet]IPSetTimeout {
	out := make(map[IPv6Subnet]IPSetTimeout, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (c *CombinedIPSet) ListGroupIPv4(id intID.ID) map[IPv4Subnet]IPSetTimeout {
	c.locker.Lock()
	defer c.locker.Unlock()
	if gs, ok := c.groups[id]; ok {
		return copyIPv4(gs.v4)
	}
	return nil
}

func (c *CombinedIPSet) ListGroupIPv6(id intID.ID) map[IPv6Subnet]IPSetTimeout {
	c.locker.Lock()
	defer c.locker.Unlock()
	if gs, ok := c.groups[id]; ok {
		return copyIPv6(gs.v6)
	}
	return nil
}

func (nh *Helper) SharedIPSet(ifaceName string) *CombinedIPSet {
	nh.ipsetMu.Lock()
	defer nh.ipsetMu.Unlock()

	if cs, ok := nh.ipsetByIf[ifaceName]; ok {
		return cs
	}
	ipset := nh.IPSet(ifaceName)
	cs := NewCombinedIPSet(ipset)
	nh.ipsetByIf[ifaceName] = cs
	return cs
}
