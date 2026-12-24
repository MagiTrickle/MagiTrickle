package netfilterTools

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
)

type PortRemap struct {
	enabled atomic.Bool
	locker  sync.Mutex

	chainName     string
	addresses     []netlink.Addr
	from          uint16
	to            uint16
	policy        PolicyScope
	policyApplied bool
	intercept     DNSIntercept
	nh            *Helper
}

// SetInterception changes only the opt-in incoming-interface DNS rules. On a
// failed update it restores both the remembered rules and the live tables.
func (r *PortRemap) SetInterception(intercept DNSIntercept) error {
	r.locker.Lock()
	defer r.locker.Unlock()
	previous := r.intercept
	r.intercept = intercept.clone()
	if !r.enabled.Load() {
		return nil
	}
	apply := func() error {
		var errs []error
		for _, ipt := range r.nh.Enabled() {
			errs = append(errs, ipt.SetChain("nat", r.chainName, r.rules(ipt)))
			errs = append(errs, ipt.Commit())
		}
		return errors.Join(errs...)
	}
	if err := apply(); err != nil {
		r.intercept = previous
		return errors.Join(err, apply())
	}
	return nil
}

// SetPolicy updates the Keenetic policy guard at the top of the PortRemap chain.
func (r *PortRemap) SetPolicy(scope PolicyScope) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.policy == scope && (!r.enabled.Load() || r.policyApplied) {
		return nil
	}
	r.policy = scope
	if !r.enabled.Load() {
		return nil
	}
	r.policyApplied = false
	var errs []error
	for _, ipt := range r.nh.Enabled() {
		if err := ipt.SetChain("nat", r.chainName, r.rules(ipt)); err != nil {
			errs = append(errs, fmt.Errorf("failed to update port remap chain: %w", err))
			continue
		}
		if err := ipt.Commit(); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	r.policyApplied = true
	return nil
}

func (r *PortRemap) rules(ipt *iptables.IPTables) [][]string {
	if r.policy.Mode == PolicyTrafficNone {
		return [][]string{{"-j", "RETURN"}}
	}
	var out [][]string
	if guard, ok := policyMarkRule(r.policy, false); ok {
		out = append(out, guard)
	}
	if r.intercept.active() {
		out = append(out, []string{"-i", "lo", "-j", "RETURN"})
		out = append(out, r.intercept.sources(ipt.Proto(), "-j", "RETURN")...)
		return append(out, r.intercept.candidates("REDIRECT", "--to-ports", strconv.Itoa(int(r.to)))...)
	}
	for _, addr := range r.addresses {
		isV4 := addr.IP.To4() != nil
		if (ipt.Proto() == iptables.ProtocolIPv4) != isV4 {
			continue
		}
		out = append(out,
			[]string{"-p", "tcp", "-d", addr.IP.String(), "--dport", strconv.Itoa(int(r.from)), "-j", "DNAT", "--to-destination", fmt.Sprintf(":%d", r.to)},
			[]string{"-p", "udp", "-d", addr.IP.String(), "--dport", strconv.Itoa(int(r.from)), "-j", "DNAT", "--to-destination", fmt.Sprintf(":%d", r.to)},
		)
	}
	return out
}

func (r *PortRemap) insertIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}

	if err := ipt.SetChain("nat", r.chainName, r.rules(ipt)); err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}

	err := ipt.Insert("nat", "PREROUTING", 1, "-j", r.chainName)
	if err != nil {
		return fmt.Errorf("failed to linking chain: %w", err)
	}

	err = ipt.Commit()
	if err != nil {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

func (r *PortRemap) deleteIPTablesRules(ipt *iptables.IPTables) error {
	if ipt == nil {
		return nil
	}
	var errs []error

	err := ipt.RegisterChainDelete("nat", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}

	err = ipt.Delete("nat", "PREROUTING", "-j", r.chainName)
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to unlinking chain: %w", err))
	}

	err = ipt.Commit()
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
	}
	return errors.Join(errs...)
}

func (r *PortRemap) enable() error {
	if !r.enabled.CompareAndSwap(false, true) {
		return nil
	}

	err := r.insertIPTablesRules(r.nh.IPTables4)
	if err != nil {
		return err
	}

	err = r.insertIPTablesRules(r.nh.IPTables6)
	if err != nil {
		return err
	}

	r.policyApplied = true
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

func (nh *Helper) PortRemap(name string, from, to uint16, addr []netlink.Addr) *PortRemap {
	return &PortRemap{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		addresses: addr,
		from:      from,
		to:        to,
	}
}
