package netfilterTools

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/coreos/go-iptables/iptables"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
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
		linkByIf: make(map[string]*IPSetToLink),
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
	}
	nh.linkByIf[ifaceName] = link
	return link
}
