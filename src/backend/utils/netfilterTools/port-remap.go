package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/coreos/go-iptables/iptables"
	"github.com/vishvananda/netlink"
)

type PortRemap struct {
	enabled atomic.Bool
	locker  sync.Mutex

	chainName string
	addresses []netlink.Addr
	from      uint16
	to        uint16
	nh        *Helper
}

func (r *PortRemap) insertIPTablesRules(ipt *iptables.IPTables, table string) error {
	if ipt == nil {
		return nil
	}
	if table == "" || table == "nat" {
		_ = ipt.DeleteIfExists("nat", "PREROUTING", "-j", r.chainName)

		var builder strings.Builder
		builder.WriteString("*nat\n")
		builder.WriteString(fmt.Sprintf(":%s - [0:0]\n", r.chainName))

		ruleCount := 0
		for _, addr := range r.addresses {
			if !((ipt.Proto() == iptables.ProtocolIPv4 && len(addr.IP) == net.IPv4len) || (ipt.Proto() == iptables.ProtocolIPv6 && len(addr.IP) == net.IPv6len)) {
				continue
			}

			if ipt.Proto() != iptables.ProtocolIPv6 {
				builder.WriteString(fmt.Sprintf("-A %s -p tcp -d %s --dport %d -j REDIRECT --to-port %d\n", r.chainName, addr.IP.String(), r.from, r.to))
				builder.WriteString(fmt.Sprintf("-A %s -p udp -d %s --dport %d -j REDIRECT --to-port %d\n", r.chainName, addr.IP.String(), r.from, r.to))
			} else {
				builder.WriteString(fmt.Sprintf("-A %s -p tcp -d %s --dport %d -j DNAT --to-destination :%d\n", r.chainName, addr.IP.String(), r.from, r.to))
				builder.WriteString(fmt.Sprintf("-A %s -p udp -d %s --dport %d -j DNAT --to-destination :%d\n", r.chainName, addr.IP.String(), r.from, r.to))
			}
			ruleCount++
		}

		if ruleCount == 0 {
			return nil
		}

		builder.WriteString(fmt.Sprintf("-I PREROUTING 1 -j %s\n", r.chainName))
		builder.WriteString("COMMIT\n")

		return applyRestore(ipt.Proto(), builder.String())
	}

	return nil
}

func (r *PortRemap) deleteIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}
	var errs []error

	err := ipt.ClearChain("nat", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	err = ipt.DeleteIfExists("nat", "PREROUTING", "-j", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
	}

	err = ipt.DeleteChain("nat", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
	}

	return errors.Join(errs...)
}

func (r *PortRemap) enable() error {
	if !r.enabled.CompareAndSwap(false, true) {
		return nil
	}

	err := r.deleteIPTablesRules(r.nh.IPTables4)
	if err != nil {
		return err
	}

	err = r.insertIPTablesRules(r.nh.IPTables4, "")
	if err != nil {
		return err
	}

	err = r.deleteIPTablesRules(r.nh.IPTables6)
	if err != nil {
		return err
	}

	err = r.insertIPTablesRules(r.nh.IPTables6, "")
	if err != nil {
		return err
	}

	return nil
}

func (r *PortRemap) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	err := r.enable()
	if err != nil {
		r.disable()
	}

	return err
}

func (r *PortRemap) disable() error {
	if !r.enabled.Load() {
		return nil
	}
	defer r.enabled.Store(false)

	var errs []error
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables4))
	errs = append(errs, r.deleteIPTablesRules(r.nh.IPTables6))
	return errors.Join(errs...)
}

func (r *PortRemap) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (r *PortRemap) NetfilterDHook(iptType, table string) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	if iptType == "" || iptType == "iptables" {
		err := r.insertIPTablesRules(r.nh.IPTables4, table)
		if err != nil {
			return err
		}
	}
	if iptType == "" || iptType == "ip6tables" {
		err := r.insertIPTablesRules(r.nh.IPTables6, table)
		if err != nil {
			return err
		}
	}

	return nil
}

func (nh *Helper) PortRemap(name string, from, to uint16, addr []netlink.Addr) *PortRemap {
	return &PortRemap{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		addresses: addr,
		from:      from,
		to:        to,
	}
}
