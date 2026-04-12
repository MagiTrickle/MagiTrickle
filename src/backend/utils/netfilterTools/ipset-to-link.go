package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const (
	Blackhole = "blackhole"
	Direct    = "direct"
)

type routeTarget struct {
	iface     netlink.Link
	ifaceName string
	gw        net.IP
}

type IPSetToLink struct {
	enabled atomic.Bool
	locker  sync.Mutex

	chainName string
	ifaceName string
	startIdx  uint32
	ipset     *IPSet
	nh        *Helper
	mark      uint32
	table     int
	ip4Rule   *netlink.Rule
	ip6Rule   *netlink.Rule
	ip4Route  [2]*netlink.Route
	ip6Route  [2]*netlink.Route
}

func (r *IPSetToLink) insertIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}

	target, err := r.resolveRouteTarget(iptablesFamily(ipt))
	if err != nil {
		return err
	}

	ipsetName := r.ipset.ipsetName
	if ipt.Proto() == iptables.ProtocolIPv4 {
		ipsetName += "_4"
	} else {
		ipsetName += "_6"
	}

	/*
		Filter Forward
	*/

	err = ipt.RegisterChainOverride("filter", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}

	if target != nil {
		err = ipt.Append("filter", r.chainName, "-o", target.ifaceName, "-m", "set", "--match-set", ipsetName, "dst", "-j", "ACCEPT")
		if err != nil {
			return fmt.Errorf("failed to fix protect for IPv4: %w", err)
		}
	}

	err = ipt.Append("filter", "FORWARD", "-j", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to append rule to PREROUTING: %w", err)
	}

	/*
		Mangle Prerouting
	*/

	err = ipt.RegisterChainOverride("mangle", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}

	for _, iptablesArgs := range [][]string{
		{"-m", "set", "--match-set", ipsetName, "dst", "-j", "MARK", "--set-mark", strconv.Itoa(int(r.mark))},
		{"-m", "set", "--match-set", ipsetName, "dst", "-j", "CONNMARK", "--save-mark"},
	} {
		err = ipt.Append("mangle", r.chainName, iptablesArgs...)
		if err != nil {
			return fmt.Errorf("failed to append rule: %w", err)
		}
	}

	err = ipt.Append("mangle", "PREROUTING", "-j", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to append rule to PREROUTING: %w", err)
	}

	/*
		NAT Postrouting
	*/

	err = ipt.RegisterChainOverride("nat", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}

	err = ipt.Append("nat", r.chainName, "-m", "set", "--match-set", ipsetName, "dst", "-j", "MASQUERADE")
	if err != nil {
		return fmt.Errorf("failed to create rule: %w", err)
	}

	err = ipt.Append("nat", "POSTROUTING", "-j", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to append rule to POSTROUTING: %w", err)
	}

	err = ipt.Commit()
	if err != nil {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

func (r *IPSetToLink) deleteIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}
	var errs []error

	/*
		Filter Forward
	*/

	err := ipt.RegisterChainDelete("filter", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	err = ipt.Delete("filter", "FORWARD", "-j", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
	}

	/*
		Mangle Prerouting
	*/

	err = ipt.RegisterChainDelete("mangle", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	err = ipt.Delete("mangle", "PREROUTING", "-j", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
	}

	/*
		NAT Postrouting
	*/

	err = ipt.RegisterChainDelete("nat", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	err = ipt.Delete("nat", "POSTROUTING", "-j", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
	}

	err = ipt.Commit()
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
	}
	return errors.Join(errs...)
}

func (r *IPSetToLink) insertIPRule() error {
	if r.nh.IPTables4 != nil {
		rule := netlink.NewRule()
		rule.Mark = r.mark
		rule.Table = r.table
		rule.Family = nl.FAMILY_V4
		_ = netlink.RuleDel(rule)
		err := netlink.RuleAdd(rule)
		if err != nil {
			return fmt.Errorf("error while mapping marked packages to table: %w", err)
		}
		r.ip4Rule = rule
	}

	if r.nh.IPTables6 != nil {
		rule := netlink.NewRule()
		rule.Mark = r.mark
		rule.Table = r.table
		rule.Family = nl.FAMILY_V6
		_ = netlink.RuleDel(rule)
		err := netlink.RuleAdd(rule)
		if err != nil {
			return fmt.Errorf("error while mapping marked packages to table: %w", err)
		}
		r.ip6Rule = rule
	}

	return nil
}

func (r *IPSetToLink) deleteIPRule() error {
	var errs []error

	if r.ip4Rule != nil {
		err := netlink.RuleDel(r.ip4Rule)
		if err != nil {
			errs = append(errs, fmt.Errorf("error while deleting rule: %w", err))
		}
		r.ip4Rule = nil
	}

	if r.ip6Rule != nil {
		err := netlink.RuleDel(r.ip6Rule)
		if err != nil {
			errs = append(errs, fmt.Errorf("error while deleting rule: %w", err))
		}
		r.ip6Rule = nil
	}

	return errors.Join(errs...)
}

func (r *IPSetToLink) insertIPRoute() error {
	var route *netlink.Route

	if r.nh.IPTables4 != nil {
		route = &netlink.Route{
			Priority: 20,
			Dst:      &net.IPNet{IP: []byte{0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0}},
			Table:    r.table,
			Type:     unix.RTN_BLACKHOLE,
			Family:   nl.FAMILY_V4,
		}
		err := netlink.RouteAdd(route)
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding ipv4 blackhole route: %w", err)
		}
		r.ip4Route[0] = route

		target, err := r.resolveRouteTarget(nl.FAMILY_V4)
		if err != nil {
			return err
		}
		if target != nil {
			route = &netlink.Route{
				Priority:  10,
				LinkIndex: target.iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0}},
			}

			if target.gw != nil {
				route.Gw = target.gw
			} else if target.iface.Attrs().Flags&net.FlagPointToPoint == 0 {
				gw, err := getGwFromIface(target.iface, nl.FAMILY_V4)
				if err != nil {
					log.Warn().Str("iface", target.ifaceName).Err(err).Msg("IPv4 gateway not found")
				} else {
					route.Gw = gw
				}
			}

			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding ipv4 iface route: %w", err)
			}
			r.ip4Route[1] = route
		}
	}

	if r.nh.IPTables6 != nil {
		route = &netlink.Route{
			Priority: 20,
			Dst:      &net.IPNet{IP: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
			Table:    r.table,
			Type:     unix.RTN_BLACKHOLE,
			Family:   nl.FAMILY_V6,
		}
		err := netlink.RouteAdd(route)
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding ipv6 blackhole route: %w", err)
		}
		r.ip6Route[0] = route

		target, err := r.resolveRouteTarget(nl.FAMILY_V6)
		if err != nil {
			return err
		}
		if target != nil {
			route = &netlink.Route{
				Priority:  10,
				LinkIndex: target.iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
				Family:    nl.FAMILY_V6,
			}

			if target.gw != nil {
				route.Gw = target.gw
			} else if target.iface.Attrs().Flags&net.FlagPointToPoint == 0 {
				gw, err := getGwFromIface(target.iface, nl.FAMILY_V6)
				if err != nil {
					log.Warn().Str("iface", target.ifaceName).Err(err).Msg("IPv6 gateway not found")
				} else {
					route.Gw = gw
				}
			}

			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding ipv6 iface route: %w", err)
			}
			r.ip6Route[1] = route
		}
	}

	return nil
}

func iptablesFamily(ipt *iptables.IPTables) int {
	if ipt.Proto() == iptables.ProtocolIPv6 {
		return nl.FAMILY_V6
	}
	return nl.FAMILY_V4
}

func isDefaultRoute(route netlink.Route) bool {
	if route.Dst == nil {
		return true
	}

	ones, bits := route.Dst.Mask.Size()
	return bits > 0 && ones == 0
}

func routeLinkIndexAndGw(route netlink.Route) (int, net.IP, bool) {
	if route.LinkIndex > 0 {
		return route.LinkIndex, route.Gw, true
	}

	for _, nextHop := range route.MultiPath {
		if nextHop.LinkIndex > 0 {
			return nextHop.LinkIndex, nextHop.Gw, true
		}
	}

	return 0, nil, false
}

func selectDefaultRoute(routes []netlink.Route) *netlink.Route {
	candidates := make([]netlink.Route, 0, len(routes))
	for _, route := range routes {
		if route.Table != unix.RT_TABLE_MAIN || !isDefaultRoute(route) {
			continue
		}
		if route.Type != 0 && route.Type != unix.RTN_UNICAST {
			continue
		}
		if _, _, ok := routeLinkIndexAndGw(route); !ok {
			continue
		}
		candidates = append(candidates, route)
	}
	if len(candidates) == 0 {
		return nil
	}

	slices.SortFunc(candidates, func(a, b netlink.Route) int {
		switch {
		case a.Priority < b.Priority:
			return -1
		case a.Priority > b.Priority:
			return 1
		case a.LinkIndex < b.LinkIndex:
			return -1
		case a.LinkIndex > b.LinkIndex:
			return 1
		default:
			return 0
		}
	})

	return &candidates[0]
}

func resolveDefaultRouteTarget(family int) (*routeTarget, error) {
	routes, err := netlink.RouteListFiltered(family, &netlink.Route{
		Table: unix.RT_TABLE_MAIN,
	}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil, fmt.Errorf("error while getting default routes: %w", err)
	}

	route := selectDefaultRoute(routes)
	if route == nil {
		return nil, nil
	}

	linkIndex, gw, ok := routeLinkIndexAndGw(*route)
	if !ok {
		return nil, nil
	}

	iface, err := netlink.LinkByIndex(linkIndex)
	if err != nil {
		return nil, fmt.Errorf("error while getting interface by index: %w", err)
	}
	if iface.Attrs().Flags&net.FlagUp == 0 {
		log.Warn().Str("iface", iface.Attrs().Name).Msg("default route interface is down")
		return nil, nil
	}

	return &routeTarget{
		iface:     iface,
		ifaceName: iface.Attrs().Name,
		gw:        gw,
	}, nil
}

func resolveNamedRouteTarget(ifaceName string, family int) (*routeTarget, error) {
	iface, err := netlink.LinkByName(ifaceName)
	if err != nil {
		if errors.As(err, &netlink.LinkNotFoundError{}) {
			log.Warn().Str("iface", ifaceName).Msg("interface not found, it can be catched later")
			return nil, nil
		}
		return nil, fmt.Errorf("error while getting interface: %w", err)
	}
	if iface.Attrs().Flags&net.FlagUp == 0 {
		log.Warn().Str("iface", ifaceName).Msg("interface is down")
		return nil, nil
	}

	target := &routeTarget{
		iface:     iface,
		ifaceName: ifaceName,
	}
	if iface.Attrs().Flags&net.FlagPointToPoint == 0 {
		gw, err := getGwFromIface(iface, family)
		if err == nil {
			target.gw = gw
		}
	}

	return target, nil
}

func (r *IPSetToLink) resolveRouteTarget(family int) (*routeTarget, error) {
	switch r.ifaceName {
	case Blackhole:
		return nil, nil
	case Direct:
		target, err := resolveDefaultRouteTarget(family)
		if err != nil {
			return nil, err
		}
		if target == nil {
			log.Warn().Str("iface", Direct).Int("family", family).Msg("default route not found")
		} else {
			log.Debug().Str("resolved_iface", target.ifaceName).Msg("resolved direct route target")
		}
		return target, nil
	default:
		return resolveNamedRouteTarget(r.ifaceName, family)
	}
}

func getGwFromIface(iface netlink.Link, family int) (net.IP, error) {
	routes, err := netlink.RouteListFiltered(family, &netlink.Route{
		LinkIndex: iface.Attrs().Index,
	}, netlink.RT_FILTER_OIF)
	if err != nil {
		return nil, err
	}
	for _, route := range routes {
		if route.Gw != nil {
			return route.Gw, nil
		}
	}
	return nil, fmt.Errorf("no gateway found for interface %s", iface.Attrs().Name)
}

func (r *IPSetToLink) deleteIPRoute() error {
	errs := make([]error, 0)

	for i := 1; i >= 0; i-- {
		if r.ip4Route[i] == nil {
			continue
		}
		err := netlink.RouteDel(r.ip4Route[i])
		if err != nil {
			errs = append(errs, fmt.Errorf("error while deleting route: %w", err))
		}
		r.ip4Route[i] = nil
	}

	for i := 1; i >= 0; i-- {
		if r.ip6Route[i] == nil {
			continue
		}
		err := netlink.RouteDel(r.ip6Route[i])
		if err != nil {
			errs = append(errs, fmt.Errorf("error while deleting route: %w", err))
		}
		r.ip6Route[i] = nil
	}

	return errors.Join(errs...)
}

func (r *IPSetToLink) refreshRoutesAndIPTables() error {
	var errs []error

	errs = append(errs, r.deleteIPRoute())
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables4))
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables6))
	if err := errors.Join(errs...); err != nil {
		return err
	}

	errs = nil
	errs = append(errs, r.insertIPRoute())
	errs = append(errs, r.insertIPTablesRules(r.nh.IPTables4))
	errs = append(errs, r.insertIPTablesRules(r.nh.IPTables6))
	return errors.Join(errs...)
}

func (r *IPSetToLink) getUnusedMarkAndTable() (idx uint32, err error) {
	// Find unused mark and table
	markMap := make(map[uint32]struct{})
	tableMap := map[int]struct{}{0: {}, 253: {}, 254: {}, 255: {}}

	rules, err := netlink.RuleList(nl.FAMILY_ALL)
	if err != nil {
		return 0, fmt.Errorf("error while getting rules: %w", err)
	}
	for _, rule := range rules {
		markMap[rule.Mark] = struct{}{}
		tableMap[rule.Table] = struct{}{}
	}

	routes, err := netlink.RouteListFiltered(nl.FAMILY_ALL, &netlink.Route{}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return 0, fmt.Errorf("error while getting routes: %w", err)
	}
	for _, route := range routes {
		tableMap[route.Table] = struct{}{}
	}

	for idx = r.startIdx; idx < 0x7ffffffe; idx++ {
		_, tableExists := tableMap[int(idx)]
		_, markExists := markMap[idx]
		if !tableExists && !markExists {
			break
		}
	}

	return idx, nil
}

func (r *IPSetToLink) enable() error {
	if !r.enabled.CompareAndSwap(false, true) {
		return nil
	}

	var err error
	idx, err := r.getUnusedMarkAndTable()
	if err != nil {
		return err
	}
	r.mark, r.table = idx, int(idx)

	err = r.insertIPRule()
	if err != nil {
		return err
	}

	err = r.insertIPRoute()
	if err != nil {
		return err
	}

	err = r.insertIPTablesRules(r.nh.IPTables4)
	if err != nil {
		return err
	}

	err = r.insertIPTablesRules(r.nh.IPTables6)
	if err != nil {
		return err
	}

	return nil
}

func (r *IPSetToLink) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	err := r.enable()
	if err != nil {
		r.disable()
	} else {
		log.Debug().
			Int("table", r.table).
			Int("mark", int(r.mark)).
			Msg("using ip table and mark")
	}

	return err
}

func (r *IPSetToLink) disable() error {
	if !r.enabled.Load() {
		return nil
	}
	defer r.enabled.Store(false)

	var errs []error
	errs = append(errs, r.deleteIPRoute())
	errs = append(errs, r.deleteIPRule())
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables4))
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables6))
	return errors.Join(errs...)
}

func (r *IPSetToLink) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (r *IPSetToLink) ClearIfDisabled() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.enabled.Load() {
		return nil
	}

	var errs []error
	errs = append(errs, r.deleteIPRoute())
	errs = append(errs, r.deleteIPRule())
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables4))
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables6))
	return errors.Join(errs...)
}

func (r *IPSetToLink) LinkUpHook(event netlink.LinkUpdate) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	if r.ifaceName != Direct && event.Link.Attrs().Name != r.ifaceName {
		return nil
	}

	return r.refreshRoutesAndIPTables()
}

func (r *IPSetToLink) RouteUpdateHook() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || r.ifaceName != Direct {
		return nil
	}

	return r.refreshRoutesAndIPTables()
}

func (nh *Helper) IPSetToLink(name string, ifaceName string, ipset *IPSet) *IPSetToLink {
	return &IPSetToLink{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		ifaceName: ifaceName,
		ipset:     ipset,
		startIdx:  nh.StartIdx,
	}
}
