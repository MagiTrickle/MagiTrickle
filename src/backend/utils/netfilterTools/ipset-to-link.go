package netfilterTools

import (
	"errors"
	"fmt"
	"math/bits"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const Blackhole = "blackhole"

// IPSetToLink направляет трафик на адреса из ipset в интерфейс: помечает
// пакеты в собственных цепочках и заводит под метку отдельную таблицу
// маршрутизации. Сами цепочки ни к чему не подключены — вызывать их
// в нужном порядке должен Router.
type IPSetToLink struct {
	enabled atomic.Bool
	locker  sync.Mutex

	chainName  string
	ifaceName  string
	startIdx   uint32
	ipsetName  string
	nh         *Helper
	mark       uint32
	table      int
	routeGuard bool
	dscpMask   uint64
	ipRules    []*netlink.Rule
	ip4Route   [2]*netlink.Route
	ip6Route   [2]*netlink.Route
}

// ChainName возвращает имя цепочек маршрута (одинаковое в filter, mangle и nat).
func (r *IPSetToLink) ChainName() string {
	return r.chainName
}

// Mark возвращает fwmark/connmark, выделенный маршруту.
func (r *IPSetToLink) Mark() uint32 {
	r.locker.Lock()
	defer r.locker.Unlock()
	return r.mark
}

// IfaceName возвращает целевой интерфейс маршрута (или Blackhole).
func (r *IPSetToLink) IfaceName() string {
	return r.ifaceName
}

// IPSetName возвращает имя ipset маршрута для указанного семейства протоколов.
func (r *IPSetToLink) IPSetName(proto iptables.Protocol) string {
	if proto == iptables.ProtocolIPv4 {
		return r.ipsetName + "_4"
	}
	return r.ipsetName + "_6"
}

// SetDSCPMask задаёт битовую маску значений DSCP (биты 1..63), пакеты с
// которыми должны направляться в этот маршрут. Вызывается до Enable.
func (r *IPSetToLink) SetDSCPMask(mask uint64) {
	r.locker.Lock()
	defer r.locker.Unlock()
	r.dscpMask = mask &^ 1
}

func dscpValues(mask uint64) []uint8 {
	mask &^= 1
	if mask == 0 {
		return nil
	}
	out := make([]uint8, 0, bits.OnesCount64(mask))
	for mask != 0 {
		d := uint8(bits.TrailingZeros64(mask))
		out = append(out, d)
		mask &= mask - 1
	}
	return out
}

func dscpNonRoutableCIDRs(proto iptables.Protocol) []string {
	if proto == iptables.ProtocolIPv6 {
		return []string{"::1/128", "fe80::/10", "ff00::/8"}
	}
	return []string{"127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4"}
}

// SetRouteGuard включает/выключает проверку connmark маршрута в цепочках filter и nat,
// чтобы исключённые политикой клиенты не попадали под ACCEPT/MASQUERADE общего ipset.
// Изменения только ставятся в очередь; Commit вызывает Router.
func (r *IPSetToLink) SetRouteGuard(enabled bool) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.routeGuard == enabled {
		return nil
	}
	r.routeGuard = enabled
	if !r.enabled.Load() {
		return nil
	}
	return errors.Join(
		r.insertIPTablesRules(r.nh.IPTables4),
		r.insertIPTablesRules(r.nh.IPTables6),
	)
}

// insertIPTablesRules регистрирует цепочки маршрута без вызова Commit:
// Router коммитит изменения всех маршрутов одной пачкой.
func (r *IPSetToLink) insertIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}

	// После DNAT пакет несёт настоящий адрес, которого в ipset нет, — маршрут узнаётся по метке.
	markHex := fmt.Sprintf("0x%x", r.mark)
	byMark := []string{"-m", "mark", "--mark", markHex}
	// Полные 32 бита: startMarkTableIndex по умолчанию 0x4D616769 (занимает биты выше 0x0fffffff).
	connmarkGuard := []string{"-m", "connmark", "!", "--mark", markHex, "-j", "RETURN"}

	ipsetName := r.ipsetName
	if ipt.Proto() == iptables.ProtocolIPv4 {
		ipsetName += "_4"
	} else {
		ipsetName += "_6"
	}

	/*
		Filter
	*/

	var filterRules [][]string
	if r.ifaceName != Blackhole {
		if r.routeGuard {
			filterRules = append(filterRules, connmarkGuard)
		}
		filterRules = append(filterRules, []string{"-o", r.ifaceName, "-m", "set", "--match-set", ipsetName, "dst", "-j", "ACCEPT"})
		if r.nh.FakeIP || r.dscpMask != 0 {
			filterRules = append(filterRules, append(append([]string{"-o", r.ifaceName}, byMark...), "-j", "ACCEPT"))
		}
	}
	if err := ipt.SetChain("filter", r.chainName, filterRules); err != nil {
		return fmt.Errorf("failed to set filter chain: %w", err)
	}

	/*
		Mangle
	*/

	markStr := strconv.Itoa(int(r.mark))
	mangleRules := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-m", "set", "--match-set", ipsetName, "dst", "-j", "MARK", "--set-mark", markStr},
		{"-m", "set", "--match-set", ipsetName, "dst", "-j", "CONNMARK", "--save-mark"}, // Without this rule, routing on Keenetic routers did not work; DO NOT REMOVE!
	}
	if dscps := dscpValues(r.dscpMask); len(dscps) > 0 {
		for _, cidr := range dscpNonRoutableCIDRs(ipt.Proto()) {
			mangleRules = append(mangleRules, []string{"-d", cidr, "-j", "RETURN"})
		}
		for _, dscp := range dscps {
			dscpStr := strconv.Itoa(int(dscp))
			mangleRules = append(mangleRules,
				[]string{"-m", "dscp", "--dscp", dscpStr, "-j", "MARK", "--set-mark", markStr},
				[]string{"-m", "dscp", "--dscp", dscpStr, "-j", "CONNMARK", "--save-mark"},
			)
		}
	}
	if err := ipt.SetChain("mangle", r.chainName, mangleRules); err != nil {
		return fmt.Errorf("failed to set mangle chain: %w", err)
	}

	/*
		NAT
	*/

	var natRules [][]string
	if r.ifaceName != Blackhole {
		if r.routeGuard {
			natRules = append(natRules, slices.Clone(connmarkGuard))
		}
		natRules = append(natRules, []string{"-m", "set", "--match-set", ipsetName, "dst", "-j", "MASQUERADE"})
		if r.nh.FakeIP || r.dscpMask != 0 {
			natRules = append(natRules, append(slices.Clone(byMark), "-j", "MASQUERADE"))
		}
	}
	if err := ipt.SetChain("nat", r.chainName, natRules); err != nil {
		return fmt.Errorf("failed to set nat chain: %w", err)
	}

	return nil
}

// deleteIPTablesRules регистрирует удаление цепочек маршрута без Commit.
func (r *IPSetToLink) deleteIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}
	var errs []error

	err := ipt.RegisterChainDelete("filter", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	err = ipt.RegisterChainDelete("mangle", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	err = ipt.RegisterChainDelete("nat", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	return errors.Join(errs...)
}

func (r *IPSetToLink) insertIPRule() error {
	nlh, release := r.nh.nl()
	defer release()
	for _, ipt := range r.nh.Enabled() {
		family := nl.FAMILY_V4
		if ipt.Proto() == iptables.ProtocolIPv6 {
			family = nl.FAMILY_V6
		}

		rule := netlink.NewRule()
		rule.Mark = r.mark
		rule.Table = r.table
		rule.Family = family
		rules := []*netlink.Rule{rule}
		if r.nh.FakeIP && r.ifaceName != Blackhole {
			// Keenetic fastnat ставит метку соединения с DNAT и на ответы, и они ушли бы обратно в интерфейс маршрута.
			// Добавляется последним: ядро ставит новое правило перед прежними.
			reply := netlink.NewRule()
			reply.Mark = r.mark
			reply.IifName = r.ifaceName
			reply.Table = unix.RT_TABLE_MAIN
			reply.SuppressPrefixlen = 0
			reply.Family = family
			rules = append(rules, reply)
		}

		for _, rule := range rules {
			_ = nlh.RuleDel(rule)
			if err := nlh.RuleAdd(rule); err != nil {
				return fmt.Errorf("error while mapping marked packages to table: %w", err)
			}
			r.ipRules = append(r.ipRules, rule)
		}
	}
	return nil
}

func (r *IPSetToLink) deleteIPRule() error {
	nlh, release := r.nh.nl()
	defer release()
	var errs []error
	for _, rule := range r.ipRules {
		if err := nlh.RuleDel(rule); err != nil && !errors.Is(err, unix.ENOENT) {
			errs = append(errs, fmt.Errorf("error while deleting rule: %w", err))
		}
	}
	r.ipRules = nil
	return errors.Join(errs...)
}

// insertIPRoute ставит недостающие маршруты. logLevel — уровень сообщений о неготовом интерфейсе.
func (r *IPSetToLink) insertIPRoute(logLevel zerolog.Level) error {
	nlh, release := r.nh.nl()
	defer release()
	if r.nh.IPTables4 != nil {
		route := &netlink.Route{
			Priority: blackholeRouteMetric,
			Dst:      &net.IPNet{IP: []byte{0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0}},
			Table:    r.table,
			Type:     unix.RTN_BLACKHOLE,
			Family:   nl.FAMILY_V4,
		}
		if err := nlh.RouteAdd(route); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding ipv4 blackhole route: %w", err)
		}
		r.ip4Route[0] = route
	}

	if r.nh.IPTables6 != nil {
		route := &netlink.Route{
			Priority: blackholeRouteMetric,
			Dst:      &net.IPNet{IP: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
			Table:    r.table,
			Type:     unix.RTN_BLACKHOLE,
			Family:   nl.FAMILY_V6,
		}
		if err := nlh.RouteAdd(route); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding ipv6 blackhole route: %w", err)
		}
		r.ip6Route[0] = route
	}

	if r.ifaceName == Blackhole {
		return nil
	}

	iface, err := nlh.LinkByName(r.ifaceName)
	if err != nil {
		if errors.As(err, &netlink.LinkNotFoundError{}) {
			log.WithLevel(logLevel).Str("iface", r.ifaceName).Msg("interface not found, it can be catched later")
			return nil
		}
		return fmt.Errorf("error while getting interface: %w", err)
	}
	if iface.Attrs().Flags&net.FlagUp == 0 {
		log.WithLevel(logLevel).Str("iface", r.ifaceName).Msg("interface is down")
		return nil
	}

	var errs []error
	if r.nh.IPTables4 != nil {
		r.ip4Route[1], err = r.updateIfaceRoute(nlh, iface, nl.FAMILY_V4, r.ip4Route[1], logLevel)
		errs = append(errs, err)
	}
	if r.nh.IPTables6 != nil {
		r.ip6Route[1], err = r.updateIfaceRoute(nlh, iface, nl.FAMILY_V6, r.ip6Route[1], logLevel)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// updateIfaceRoute приводит маршрут через интерфейс к его текущему состоянию. current — маршрут, поставленный в прошлый
// раз; ядро могло его уже удалить (например, когда интерфейс опускался), поэтому он добавляется заново в любом случае.
func (r *IPSetToLink) updateIfaceRoute(nlh *netlink.Handle, iface netlink.Link, family int, current *netlink.Route, logLevel zerolog.Level) (*netlink.Route, error) {
	ipLen := net.IPv4len
	if family == nl.FAMILY_V6 {
		ipLen = net.IPv6len
	}

	route := &netlink.Route{
		Priority:  deviceRouteMetric,
		LinkIndex: iface.Attrs().Index,
		Table:     r.table,
		Family:    family,
		Dst:       &net.IPNet{IP: make(net.IP, ipLen), Mask: make(net.IPMask, ipLen)},
	}

	if iface.Attrs().Flags&net.FlagPointToPoint == 0 {
		gateway, err := r.getGwFromIface(nlh, iface, family)
		if err != nil {
			log.WithLevel(logLevel).Str("iface", r.ifaceName).Err(err).Int("family", family).Msg("gateway not found")
		} else {
			route.Gw = gateway
		}
	}

	deleted := false
	if current != nil && (current.LinkIndex != route.LinkIndex || route.Gw != nil && !route.Gw.Equal(current.Gw)) {
		// ENODEV: интерфейс пересоздан, и маршрут удалён вместе с прежним.
		if err := nlh.RouteDel(current); err != nil && !errors.Is(err, unix.ESRCH) && !errors.Is(err, unix.ENODEV) {
			return current, fmt.Errorf("error deleting iface route: %w", err)
		}
		deleted = true
	}

	if err := nlh.RouteAdd(route); err != nil {
		if errors.Is(err, unix.ENODEV) {
			log.WithLevel(logLevel).Str("iface", r.ifaceName).Int("family", family).Msg("interface not ready for this IP family, skipping route")
			if deleted {
				return nil, nil
			}
			return current, nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return nil, fmt.Errorf("error adding iface route: %w", err)
		}
		if current != nil && !deleted {
			// Прежний маршрут на месте; шлюз в route мог не определиться.
			return current, nil
		}
	}
	return route, nil
}

func (r *IPSetToLink) getGwFromIface(nlh *netlink.Handle, iface netlink.Link, family int) (net.IP, error) {
	routes, err := nlh.RouteListFiltered(family, &netlink.Route{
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
	nlh, release := r.nh.nl()
	defer release()

	for i := 1; i >= 0; i-- {
		if r.ip4Route[i] == nil {
			continue
		}
		err := nlh.RouteDel(r.ip4Route[i])
		if err != nil && !errors.Is(err, unix.ESRCH) {
			errs = append(errs, fmt.Errorf("error while deleting route: %w", err))
		}
		r.ip4Route[i] = nil
	}

	for i := 1; i >= 0; i-- {
		if r.ip6Route[i] == nil {
			continue
		}
		err := nlh.RouteDel(r.ip6Route[i])
		if err != nil && !errors.Is(err, unix.ESRCH) {
			errs = append(errs, fmt.Errorf("error while deleting route: %w", err))
		}
		r.ip6Route[i] = nil
	}

	return errors.Join(errs...)
}

func (r *IPSetToLink) getUnusedMarkAndTable() (idx uint32, err error) {
	// Find unused mark and table
	markMap := make(map[uint32]struct{})
	tableMap := map[int]struct{}{0: {}, 253: {}, 254: {}, 255: {}}
	nlh, release := r.nh.nl()
	defer release()

	rules, err := nlh.RuleList(nl.FAMILY_ALL)
	if err != nil {
		return 0, fmt.Errorf("error while getting rules: %w", err)
	}
	for _, rule := range rules {
		markMap[rule.Mark] = struct{}{}
		tableMap[rule.Table] = struct{}{}
	}

	routes, err := nlh.RouteListFiltered(nl.FAMILY_ALL, &netlink.Route{}, netlink.RT_FILTER_TABLE)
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
	if r.dscpMask != 0 {
		ensureDSCPModule()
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

	err = r.insertIPRoute(zerolog.WarnLevel)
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

// Enable raises ip rules/routes and stages iptables chains; caller (Router) commits iptables.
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

// Disable removes ip rules/routes and stages iptables chain deletions; caller (Router) commits iptables.
func (r *IPSetToLink) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (r *IPSetToLink) LinkUpHook(event netlink.LinkUpdate) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || event.Link.Attrs().Name != r.ifaceName {
		return nil
	}

	return r.insertIPRoute(zerolog.WarnLevel)
}

// Refresh восстанавливает маршруты и потерянные ip rule, если они разошлись с состоянием ядра:
// шлюз появляется в таблице main позже событий интерфейса, а прошивка может снести ip rule или события потеряются.
func (r *IPSetToLink) Refresh() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}
	return errors.Join(
		r.ensureIPRules(),
		r.insertIPRoute(zerolog.DebugLevel),
	)
}

func (r *IPSetToLink) ensureIPRules() error {
	if len(r.ipRules) == 0 {
		return nil
	}
	nlh, release := r.nh.nl()
	defer release()

	byFamily := make(map[int][]*netlink.Rule, 2)
	for _, rule := range r.ipRules {
		byFamily[rule.Family] = append(byFamily[rule.Family], rule)
	}

	var errs []error
	for family, wantRules := range byFamily {
		existing, err := nlh.RuleList(family)
		if err != nil {
			errs = append(errs, fmt.Errorf("error while listing rules: %w", err))
			continue
		}
		toRestore := rulesToRestore(existing, wantRules)
		if len(toRestore) == 0 {
			continue
		}
		// Re-install only from the first missing rule onward so untouched higher-index rules stay in place,
		// while FakeIP's reply rule still lands ahead of a re-added fwmark rule.
		for _, want := range toRestore {
			_ = nlh.RuleDel(want)
			if err := nlh.RuleAdd(want); err != nil {
				errs = append(errs, fmt.Errorf("error while restoring ip rule: %w", err))
				continue
			}
			log.Warn().
				Uint32("mark", want.Mark).
				Int("table", want.Table).
				Str("iif", want.IifName).
				Int("family", want.Family).
				Msg("restored missing ip rule")
		}
	}
	return errors.Join(errs...)
}

// rulesToRestore returns the suffix of wantRules starting at the first missing rule.
// When only FakeIP's trailing reply rule is missing, the existing fwmark rule is left untouched.
func rulesToRestore(existing []netlink.Rule, wantRules []*netlink.Rule) []*netlink.Rule {
	for i, want := range wantRules {
		if !ruleExists(existing, want) {
			return wantRules[i:]
		}
	}
	return nil
}

func ruleExists(existing []netlink.Rule, want *netlink.Rule) bool {
	for i := range existing {
		cur := &existing[i]
		if cur.Mark == want.Mark &&
			cur.Table == want.Table &&
			cur.IifName == want.IifName &&
			cur.SuppressPrefixlen == want.SuppressPrefixlen {
			return true
		}
	}
	return false
}

func (r *IPSetToLink) AddrChangeHook(event netlink.AddrUpdate) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || r.ifaceName == Blackhole {
		return nil
	}

	nlh, release := r.nh.nl()
	defer release()
	iface, err := nlh.LinkByName(r.ifaceName)
	if err != nil {
		return fmt.Errorf("error while getting interface: %w", err)
	}
	if iface.Attrs().Index != event.LinkIndex {
		return nil
	}

	var errs []error
	if r.nh.IPTables4 != nil {
		r.ip4Route[1], err = r.updateIfaceRoute(nlh, iface, nl.FAMILY_V4, r.ip4Route[1], zerolog.WarnLevel)
		errs = append(errs, err)
	}
	if r.nh.IPTables6 != nil {
		r.ip6Route[1], err = r.updateIfaceRoute(nlh, iface, nl.FAMILY_V6, r.ip6Route[1], zerolog.WarnLevel)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// IPSetToLink связывает ipset с интерфейсом. Правила ссылаются на ipset по
// имени, поэтому набор под этим именем можно атомарно подменить (IPSet.Swap).
func (nh *Helper) IPSetToLink(name string, ifaceName string, ipsetName string) *IPSetToLink {
	return &IPSetToLink{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		ifaceName: ifaceName,
		ipsetName: ipsetName,
		startIdx:  nh.StartIdx,
	}
}
