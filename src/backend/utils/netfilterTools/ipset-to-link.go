package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/coreos/go-iptables/iptables"
	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const Blackhole = "blackhole"

type IPSetToLink struct {
	enabled atomic.Bool
	locker  sync.Mutex

	chainName string
	ifaceName string
	ipsets    map[string]*IPSet
	ipsetRefs map[string]int
	nh        *Helper
	mark      uint32
	table     int
	ip4Rule   *netlink.Rule
	ip6Rule   *netlink.Rule
	ip4Route  [3]*netlink.Route
	ip6Route  [3]*netlink.Route
}

func (r *IPSetToLink) insertIPTablesRules(ipt *iptables.IPTables, table string) error {
	if ipt == nil {
		return nil
	}

	var builder strings.Builder
	if len(r.ipsets) == 0 {
		return nil
	}

	if table == "" || table == "filter" {
		builder.WriteString("*filter\n")
		builder.WriteString(fmt.Sprintf(":%s - [0:0]\n", r.chainName))
		if r.ifaceName != Blackhole {
			builder.WriteString(fmt.Sprintf("-A %s -o %s -j ACCEPT\n", r.chainName, r.ifaceName))
		}
		for _, ipset := range r.ipsets {
			if ipt.Proto() == iptables.ProtocolIPv4 {
				builder.WriteString(fmt.Sprintf("-A FORWARD -m set --match-set %s_4 dst -j %s\n", ipset.ipsetName, r.chainName))
			} else {
				builder.WriteString(fmt.Sprintf("-A FORWARD -m set --match-set %s_6 dst -j %s\n", ipset.ipsetName, r.chainName))
			}
		}
		builder.WriteString("COMMIT\n")
	}

	if table == "" || table == "mangle" {
		builder.WriteString("*mangle\n")
		builder.WriteString(fmt.Sprintf(":%s - [0:0]\n", r.chainName))
		builder.WriteString(fmt.Sprintf("-A %s -j MARK --set-mark %d\n", r.chainName, r.mark))
		builder.WriteString(fmt.Sprintf("-A %s -j CONNMARK --save-mark\n", r.chainName))
		for _, ipset := range r.ipsets {
			if ipt.Proto() == iptables.ProtocolIPv4 {
				builder.WriteString(fmt.Sprintf("-A PREROUTING -m set --match-set %s_4 dst -j %s\n", ipset.ipsetName, r.chainName))
			} else {
				builder.WriteString(fmt.Sprintf("-A PREROUTING -m set --match-set %s_6 dst -j %s\n", ipset.ipsetName, r.chainName))
			}
		}
		builder.WriteString("COMMIT\n")
	}

	if table == "" || table == "nat" {
		builder.WriteString("*nat\n")
		builder.WriteString(fmt.Sprintf(":%s - [0:0]\n", r.chainName))
		builder.WriteString(fmt.Sprintf("-A %s -j MASQUERADE\n", r.chainName))
		for _, ipset := range r.ipsets {
			if ipt.Proto() == iptables.ProtocolIPv4 {
				builder.WriteString(fmt.Sprintf("-A POSTROUTING -m set --match-set %s_4 dst -j %s\n", ipset.ipsetName, r.chainName))
			} else {
				builder.WriteString(fmt.Sprintf("-A POSTROUTING -m set --match-set %s_6 dst -j %s\n", ipset.ipsetName, r.chainName))
			}
		}
		builder.WriteString("COMMIT\n")
	}

	return applyRestore(ipt.Proto(), builder.String())
}

func (r *IPSetToLink) deleteIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}
	var errs []error

	iptErr := new(*iptables.Error)

	err := ipt.ClearChain("filter", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	for _, ipset := range r.ipsets {
		if ipt.Proto() == iptables.ProtocolIPv4 {
			err = ipt.DeleteIfExists("filter", "FORWARD", "-m", "set", "--match-set", ipset.ipsetName+"_4", "dst", "-j", r.chainName)
		} else {
			err = ipt.DeleteIfExists("filter", "FORWARD", "-m", "set", "--match-set", ipset.ipsetName+"_6", "dst", "-j", r.chainName)
		}
		if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
			errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
		}
	}

	err = ipt.DeleteChain("filter", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	err = ipt.ClearChain("mangle", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	for _, ipset := range r.ipsets {
		if ipt.Proto() == iptables.ProtocolIPv4 {
			err = ipt.DeleteIfExists("mangle", "PREROUTING", "-m", "set", "--match-set", ipset.ipsetName+"_4", "dst", "-j", r.chainName)
		} else {
			err = ipt.DeleteIfExists("mangle", "PREROUTING", "-m", "set", "--match-set", ipset.ipsetName+"_6", "dst", "-j", r.chainName)
		}
		if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
			errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
		}
	}

	err = ipt.DeleteChain("mangle", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	err = ipt.ClearChain("nat", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	for _, ipset := range r.ipsets {
		if ipt.Proto() == iptables.ProtocolIPv4 {
			err = ipt.DeleteIfExists("nat", "POSTROUTING", "-m", "set", "--match-set", ipset.ipsetName+"_4", "dst", "-j", r.chainName)
		} else {
			err = ipt.DeleteIfExists("nat", "POSTROUTING", "-m", "set", "--match-set", ipset.ipsetName+"_6", "dst", "-j", r.chainName)
		}
		if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
			errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
		}
	}

	err = ipt.DeleteChain("nat", r.chainName)
	if err != nil && !(errors.As(err, iptErr) && (*iptErr).ExitStatus() == 2) {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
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
			Dst:    &net.IPNet{IP: []byte{0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0}},
			Table:  r.table,
			Type:   unix.RTN_BLACKHOLE,
			Family: nl.FAMILY_V4,
		}
		err := netlink.RouteAdd(route)
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding route: %w", err)
		}
		r.ip4Route[0] = route

		if r.ifaceName != Blackhole {
			iface, err := netlink.LinkByName(r.ifaceName)
			if err != nil {
				if errors.As(err, &netlink.LinkNotFoundError{}) {
					log.Warn().Str("iface", r.ifaceName).Msg("interface not found, it can be catched later")
					return nil
				}
				return fmt.Errorf("error while getting interface: %w", err)
			}
			if iface.Attrs().Flags&net.FlagUp == 0 {
				log.Warn().Str("iface", r.ifaceName).Msg("interface is down")
				return nil
			}

			route = &netlink.Route{
				LinkIndex: iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{0, 0, 0, 0}, Mask: []byte{128, 0, 0, 0}},
			}
			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding route: %w", err)
			}
			r.ip4Route[1] = route

			route = &netlink.Route{
				LinkIndex: iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{128, 0, 0, 0}, Mask: []byte{128, 0, 0, 0}},
			}
			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding route: %w", err)
			}
			r.ip4Route[2] = route
		}
	}

	if r.nh.IPTables6 != nil {
		route = &netlink.Route{
			Dst:    &net.IPNet{IP: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
			Table:  r.table,
			Type:   unix.RTN_BLACKHOLE,
			Family: nl.FAMILY_V6,
		}
		err := netlink.RouteAdd(route)
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("error while adding route: %w", err)
		}
		r.ip6Route[0] = route

		if r.ifaceName != Blackhole {
			iface, err := netlink.LinkByName(r.ifaceName)
			if err != nil {
				if errors.As(err, &netlink.LinkNotFoundError{}) {
					log.Warn().Str("iface", r.ifaceName).Msg("interface not found, it can be catched later")
					return nil
				}
				return fmt.Errorf("error while getting interface: %w", err)
			}
			if iface.Attrs().Flags&net.FlagUp == 0 {
				log.Warn().Str("iface", r.ifaceName).Msg("interface is down")
				return nil
			}

			route = &netlink.Route{
				LinkIndex: iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{128, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
				Family:    nl.FAMILY_V6,
			}
			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding route: %w", err)
			}
			r.ip6Route[1] = route

			route = &netlink.Route{
				LinkIndex: iface.Attrs().Index,
				Table:     r.table,
				Dst:       &net.IPNet{IP: []byte{128, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, Mask: []byte{128, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
				Family:    nl.FAMILY_V6,
			}
			err = netlink.RouteAdd(route)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("error while adding route: %w", err)
			}
			r.ip6Route[2] = route
		}
	}

	return nil
}

func (r *IPSetToLink) deleteIPRoute() error {
	errs := make([]error, 0)

	for i := 2; i >= 0; i-- {
		if r.ip4Route[i] == nil {
			continue
		}
		err := netlink.RouteDel(r.ip4Route[i])
		if err != nil {
			errs = append(errs, fmt.Errorf("error while deleting route: %w", err))
		}
		r.ip4Route[i] = nil
	}

	for i := 2; i >= 0; i-- {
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

func (r *IPSetToLink) getUnusedMarkAndTable() (idx uint32, err error) {
	return r.nh.NextMarkAndTable()
}

func (r *IPSetToLink) applyTablesLocked(table string) error {
	if len(r.ipsets) == 0 {
		return nil
	}

	if err := r.deleteIPTablesRules(r.nh.IPTables4); err != nil {
		return err
	}
	if err := r.deleteIPTablesRules(r.nh.IPTables6); err != nil {
		return err
	}

	if err := r.insertIPTablesRules(r.nh.IPTables4, table); err != nil {
		return err
	}
	if err := r.insertIPTablesRules(r.nh.IPTables6, table); err != nil {
		return err
	}
	return nil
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

	if err := r.applyTablesLocked(""); err != nil {
		return err
	}

	err = r.insertIPRule()
	if err != nil {
		return err
	}

	err = r.insertIPRoute()
	if err != nil {
		return err
	}

	return nil
}

func (r *IPSetToLink) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.enable()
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

func (r *IPSetToLink) AddIPSet(ipset *IPSet) error {
	if ipset == nil {
		return nil
	}
	r.locker.Lock()
	defer r.locker.Unlock()

	ref := r.ipsetRefs[ipset.ipsetName]
	ref++
	r.ipsetRefs[ipset.ipsetName] = ref
	r.ipsets[ipset.ipsetName] = ipset
	if ref > 1 {
		return nil
	}

	if err := r.enable(); err != nil {
		delete(r.ipsets, ipset.ipsetName)
		delete(r.ipsetRefs, ipset.ipsetName)
		return err
	}

	log.Debug().
		Int("table", r.table).
		Int("mark", int(r.mark)).
		Str("ipset", ipset.ipsetName).
		Msg("linked ipset to interface")

	return r.applyTablesLocked("")
}

func (r *IPSetToLink) RemoveIPSet(ipset *IPSet) error {
	if ipset == nil {
		return nil
	}
	r.locker.Lock()
	defer r.locker.Unlock()

	if ref, ok := r.ipsetRefs[ipset.ipsetName]; ok {
		ref--
		if ref <= 0 {
			delete(r.ipsetRefs, ipset.ipsetName)
			delete(r.ipsets, ipset.ipsetName)
		} else {
			r.ipsetRefs[ipset.ipsetName] = ref
		}
	}

	if len(r.ipsets) == 0 {
		return r.disable()
	}

	return r.applyTablesLocked("")
}

func (r *IPSetToLink) NetfilterDHook(iptType, table string) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	if iptType == "" || iptType == "iptables" {
		if err := r.applyTablesLocked(table); err != nil {
			return err
		}
	}
	if iptType == "" || iptType == "ip6tables" {
		if err := r.applyTablesLocked(table); err != nil {
			return err
		}
	}

	return nil
}

func (r *IPSetToLink) LinkUpdateHook(event netlink.LinkUpdate) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() || event.Link.Attrs().Name != r.ifaceName {
		return nil
	}

	var errs []error
	errs = append(errs, r.insertIPRoute())
	return errors.Join(errs...)
}

func (nh *Helper) IPSetToLink(name string, ifaceName string, ipset *IPSet) *IPSetToLink {
	return nh.SharedIPSetToLink(ifaceName)
}
