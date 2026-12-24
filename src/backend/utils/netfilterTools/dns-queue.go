package netfilterTools

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/rs/zerolog/log"

	"magitrickle/utils/iptables"
)

// DNSQueue отправляет в NFQUEUE (mangle POSTROUTING) DNS-ответы (UDP/TCP с порта 53), уходящие через любой интерфейс,
// кроме lo: клиенты есть не только в Link (гостевые сети, VPN-серверы), а ответы через lo — запросы самого роутера.
// С --queue-bypass пакеты идут мимо очереди без слушателя. Переход ставится в конец цепочки, чтобы правила ndm (TTL, IPsec) тоже применились.
type DNSQueue struct {
	// locker защищает enabled, policy, routeMarks, hasSubchain и policyApplied.
	locker  sync.Mutex
	enabled bool

	chainName     string
	queueNum      uint16
	policy        PolicyScope
	routeMarks    []uint32
	hasSubchain   bool
	policyApplied bool
	nh            *Helper
}

func (nh *Helper) DNSQueue(name string, queueNum uint16) *DNSQueue {
	return &DNSQueue{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		queueNum:  queueNum,
	}
}

func (r *DNSQueue) queueChainName() string {
	return r.chainName + "_Q"
}

func (r *DNSQueue) usesSubchain() bool {
	return r.policy.Mode == PolicyTrafficInclude && len(r.routeMarks) > 0
}

func normalizeRouteMarks(marks []uint32) []uint32 {
	if len(marks) == 0 {
		return nil
	}
	out := make([]uint32, 0, len(marks))
	for _, m := range marks {
		if m != 0 {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// SetPolicy updates the Keenetic policy connmark guard at the top of the DNSQueue chain.
func (r *DNSQueue) SetPolicy(scope PolicyScope) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.policy == scope && (!r.enabled || r.policyApplied) {
		return nil
	}
	r.policy = scope
	if !r.enabled {
		return nil
	}
	return r.applyLocked()
}

// SetRouteMarks updates active MT route marks accepted alongside the Keenetic policy mark in include mode.
// When an external DNS server IP is matched by an MT route ipset, IPSetToLink overwrites ct->mark with
// the route mark (only after the client passed MT_ROUTING's policy gate); accepting those marks keeps
// NFQUEUE DNS interception working for included clients.
func (r *DNSQueue) SetRouteMarks(marks []uint32) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	next := normalizeRouteMarks(marks)
	if slices.Equal(r.routeMarks, next) && (!r.enabled || r.policy.Mode != PolicyTrafficInclude || r.policyApplied) {
		return nil
	}
	r.routeMarks = next
	if !r.enabled || r.policy.Mode != PolicyTrafficInclude {
		return nil
	}
	return r.applyLocked()
}

func (r *DNSQueue) applyLocked() error {
	r.policyApplied = false
	if r.usesSubchain() {
		r.hasSubchain = true
	}
	var errs []error
	for _, ipt := range r.nh.Enabled() {
		errs = append(errs, r.commitChain(ipt))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	r.hasSubchain = r.usesSubchain()
	r.policyApplied = true
	return nil
}

// queueRules возвращает NFQUEUE-правила. С byOrigPort добавляются правила по порту исходного запроса (conntrack): в mangle
// POSTROUTING порт ответа ещё не возвращён из REDIRECT, и ответы на запросы, перенаправленные прошивкой (например,
// политики Keenetic: 53 -> 41100), идут не с порта 53. Модуля conntrack может не быть, поэтому они необязательны.
func (r *DNSQueue) queueRules(byOrigPort bool) [][]string {
	var rules [][]string
	queue := []string{"-j", "NFQUEUE", "--queue-num", strconv.Itoa(int(r.queueNum)), "--queue-bypass"}
	for _, proto := range []string{"udp", "tcp"} {
		rules = append(rules, append([]string{"!", "-o", "lo", "-p", proto, "--sport", "53"}, queue...))
	}
	if byOrigPort {
		for _, proto := range []string{"udp", "tcp"} {
			rules = append(rules, append([]string{
				"!", "-o", "lo", "-p", proto, "-m", "conntrack", "--ctdir", "REPLY", "--ctorigdstport", "53",
			}, queue...))
		}
	}
	return rules
}

func (r *DNSQueue) rules(byOrigPort bool) [][]string {
	if r.policy.Mode == PolicyTrafficNone {
		return [][]string{{"-j", "RETURN"}}
	}
	var rules [][]string
	// DNS replies in mangle POSTROUTING carry the client's Keenetic policy mark in conntrack mark
	// (saved by Keenetic's _NDM_HOTSPOT_PREROUTING_MANGLE on the DNS query).
	if guard, ok := policyMarkRule(r.policy, true); ok {
		rules = append(rules, guard)
	}
	return append(rules, r.queueRules(byOrigPort)...)
}

func (r *DNSQueue) includeDispatchRules() [][]string {
	target := r.queueChainName()
	rules := make([][]string, 0, 1+len(r.routeMarks))
	markExpr := fmt.Sprintf("0x%x/0x%x", r.policy.Mark&PolicyMarkMask, PolicyMarkMask)
	rules = append(rules, []string{"-m", "connmark", "--mark", markExpr, "-g", target})
	for _, m := range r.routeMarks {
		rules = append(rules, []string{"-m", "connmark", "--mark", fmt.Sprintf("0x%x", m), "-g", target})
	}
	return rules
}

func (r *DNSQueue) stageChains(ipt *iptables.IPTables, byOrigPort bool) error {
	if r.usesSubchain() {
		if err := ipt.SetChain("mangle", r.queueChainName(), r.queueRules(byOrigPort)); err != nil {
			return fmt.Errorf("failed to create queue subchain: %w", err)
		}
		if err := ipt.SetChain("mangle", r.chainName, r.includeDispatchRules()); err != nil {
			return fmt.Errorf("failed to create chain: %w", err)
		}
		return nil
	}
	if err := ipt.SetChain("mangle", r.chainName, r.rules(byOrigPort)); err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}
	if r.hasSubchain {
		if err := ipt.RegisterChainDelete("mangle", r.queueChainName()); err != nil {
			return fmt.Errorf("failed to delete queue subchain: %w", err)
		}
	}
	return nil
}

func (r *DNSQueue) commitChain(ipt *iptables.IPTables) error {
	if err := r.stageChains(ipt, true); err != nil {
		return err
	}
	err := ipt.Commit()
	if err == nil {
		return nil
	}
	if r.policy.Mode == PolicyTrafficNone {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	// Скорее всего, ядро без conntrack: остаются только правила по порту ответа (policy guard сохраняется).
	log.Warn().Err(err).Msg("NFQUEUE rules by original port failed, retrying without them")
	if err := r.stageChains(ipt, false); err != nil {
		return err
	}
	if err := ipt.Commit(); err != nil {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

func (r *DNSQueue) insertIPTablesRules(ipt *iptables.IPTables) error {
	if err := r.stageChains(ipt, true); err != nil {
		return err
	}
	if err := ipt.Append("mangle", "POSTROUTING", "-j", r.chainName); err != nil {
		return fmt.Errorf("failed to link chain: %w", err)
	}
	err := ipt.Commit()
	if err == nil {
		return nil
	}
	if r.policy.Mode == PolicyTrafficNone {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	// Скорее всего, ядро без conntrack: остаются только правила по порту ответа.
	log.Warn().Err(err).Msg("NFQUEUE rules by original port failed, retrying without them")
	if err := r.stageChains(ipt, false); err != nil {
		return err
	}
	if err := ipt.Commit(); err != nil {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

func (r *DNSQueue) deleteIPTablesRules(ipt *iptables.IPTables) error {
	var errs []error
	if err := ipt.RegisterChainDelete("mangle", r.chainName); err != nil {
		errs = append(errs, fmt.Errorf("failed to clear chain: %w", err))
	}
	if err := ipt.Delete("mangle", "POSTROUTING", "-j", r.chainName); err != nil {
		errs = append(errs, fmt.Errorf("failed to unlink chain: %w", err))
	}
	if err := ipt.Commit(); err != nil {
		errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
	}
	if r.hasSubchain {
		// Commit subchain deletion separately so the parent chain's -g reference is removed first.
		if err := ipt.RegisterChainDelete("mangle", r.queueChainName()); err != nil {
			errs = append(errs, fmt.Errorf("failed to clear queue subchain: %w", err))
		}
		if err := ipt.Commit(); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit queue subchain removal: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Enable ставит правила; при ошибке iptables остаётся как было.
func (r *DNSQueue) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.enabled {
		return nil
	}
	r.enabled = true
	if r.usesSubchain() {
		r.hasSubchain = true
	}
	for _, ipt := range r.nh.Enabled() {
		if err := r.insertIPTablesRules(ipt); err != nil {
			_ = r.disable()
			return err
		}
	}
	r.hasSubchain = r.usesSubchain()
	r.policyApplied = true
	return nil
}

func (r *DNSQueue) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (r *DNSQueue) disable() error {
	if !r.enabled {
		return nil
	}
	r.enabled = false
	var errs []error
	for _, ipt := range r.nh.Enabled() {
		errs = append(errs, r.deleteIPTablesRules(ipt))
	}
	r.hasSubchain = false
	return errors.Join(errs...)
}
