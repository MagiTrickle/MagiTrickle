package netfilterTools

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog/log"
)

var ErrFakeNATDisabled = errors.New("fake NAT is disabled")

// NATMapping — подменный адрес и настоящий, на который он транслируется.
type NATMapping struct {
	Fake, Real netip.Addr
}

// FakeNAT транслирует (DNAT) подменные адреса пула в настоящие. Метка маршрута ставится раньше, в mangle PREROUTING,
// где адрес ещё подменный: поэтому домены с общим настоящим адресом различимы.
type FakeNAT struct {
	// locker защищает enabled и упорядочивает изменения цепочки.
	locker  sync.Mutex
	enabled bool

	chainName string
	pool      []netip.Prefix
	nh        *Helper
}

// Цепочки nat с переходами в цепочку трансляции: OUTPUT — для запросов самого роутера.
var fakeNATHooks = []string{"PREROUTING", "OUTPUT"}

// Цепочки filter для сброса не-транслированных пакетов в пул FakeIP (после nat PREROUTING/OUTPUT).
var fakeNATRejectHooks = []string{"FORWARD", "OUTPUT"}

func (nh *Helper) FakeNAT(name string, pool []netip.Prefix) *FakeNAT {
	return &FakeNAT{nh: nh, chainName: nh.ChainPrefix + name, pool: pool}
}

func sameFamily(ipt *iptables.IPTables, addr netip.Addr) bool {
	return addr.Is4() == (ipt.Proto() == iptables.ProtocolIPv4)
}

func (r *FakeNAT) jumps(ipt *iptables.IPTables) [][]string {
	var jumps [][]string
	for _, prefix := range r.pool {
		if sameFamily(ipt, prefix.Addr()) {
			jumps = append(jumps, []string{"-d", prefix.String(), "-j", r.chainName})
		}
	}
	return jumps
}

func (r *FakeNAT) rules(ipt *iptables.IPTables, mappings []NATMapping) [][]string {
	var rules [][]string
	for _, m := range mappings {
		if sameFamily(ipt, m.Fake) {
			host := netip.PrefixFrom(m.Fake, m.Fake.BitLen())
			rules = append(rules, []string{"-d", host.String(), "-j", "DNAT", "--to-destination", m.Real.String()})
		}
	}
	return rules
}

// Enable создаёт пустую цепочку трансляции; при ошибке iptables остаётся как было.
// PREROUTING и OUTPUT должны быть зарегистрированы через RegisterChainPatch.
func (r *FakeNAT) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if r.enabled {
		return nil
	}
	r.enabled = true
	for _, ipt := range r.nh.Enabled() {
		if err := r.insertIPTablesRules(ipt); err != nil {
			_ = r.disable()
			return err
		}
	}
	return nil
}

func (r *FakeNAT) rejectRules(ipt *iptables.IPTables) [][]string {
	icmpReject := "icmp-host-unreachable"
	if ipt.Proto() == iptables.ProtocolIPv6 {
		icmpReject = "icmp6-addr-unreachable"
	}
	var rules [][]string
	for _, prefix := range r.pool {
		if !sameFamily(ipt, prefix.Addr()) {
			continue
		}
		cidr := prefix.String()
		rules = append(rules,
			[]string{"-d", cidr, "-p", "tcp", "-j", "REJECT", "--reject-with", "tcp-reset"},
			[]string{"-d", cidr, "-j", "REJECT", "--reject-with", icmpReject},
		)
	}
	return rules
}

func (r *FakeNAT) dropRules(ipt *iptables.IPTables) [][]string {
	var rules [][]string
	for _, prefix := range r.pool {
		if sameFamily(ipt, prefix.Addr()) {
			rules = append(rules, []string{"-d", prefix.String(), "-j", "DROP"})
		}
	}
	return rules
}

func (r *FakeNAT) activeRejectHooks(ipt *iptables.IPTables) []string {
	var hooks []string
	for _, chain := range fakeNATRejectHooks {
		if ipt.HasChain("filter", chain) {
			hooks = append(hooks, chain)
		}
	}
	return hooks
}

func (r *FakeNAT) insertIPTablesRules(ipt *iptables.IPTables) error {
	if err := ipt.SetChain("nat", r.chainName, nil); err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}
	for _, chain := range fakeNATHooks {
		for _, jump := range r.jumps(ipt) {
			// В начало: первый же чужой DNAT или REDIRECT закончил бы обход таблицы.
			if err := ipt.Insert("nat", chain, 1, jump...); err != nil {
				return fmt.Errorf("failed to link chain to %s: %w", chain, err)
			}
		}
	}
	rejectRules, hooks := r.rejectRules(ipt), r.activeRejectHooks(ipt)
	hasReject := len(rejectRules) > 0 && len(hooks) > 0
	if hasReject {
		if err := ipt.SetChain("filter", r.chainName, rejectRules); err != nil {
			return fmt.Errorf("failed to create filter chain: %w", err)
		}
		for _, chain := range hooks {
			if err := ipt.Insert("filter", chain, 1, "-j", r.chainName); err != nil {
				return fmt.Errorf("failed to link filter chain to %s: %w", chain, err)
			}
		}
	}
	if err := ipt.Commit(); err != nil {
		if hasReject {
			// Ядро без xt_REJECT / ip6t_REJECT: откатываемся на DROP,
			// чтобы не сорвать запуск FakeIP и сохранить защиту от утечек.
			log.Warn().Err(err).Int("proto", int(ipt.Proto())).Msg("fake IP REJECT rules failed, falling back to DROP")
			if setErr := ipt.SetChain("filter", r.chainName, r.dropRules(ipt)); setErr == nil {
				if retryErr := ipt.Commit(); retryErr == nil {
					return nil
				}
			}
		}
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

// Add добавляет трансляции; после возврата они действуют. Вызывающий следит, чтобы подменные адреса не повторялись.
func (r *FakeNAT) Add(mappings []NATMapping) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled {
		return ErrFakeNATDisabled
	}
	for _, ipt := range r.nh.Enabled() {
		rules := r.rules(ipt, mappings)
		if len(rules) == 0 {
			continue
		}
		if err := ipt.AppendLive("nat", r.chainName, rules); err != nil {
			return fmt.Errorf("failed to add translations: %w", err)
		}
	}
	return nil
}

// Set заменяет все трансляции на mappings.
func (r *FakeNAT) Set(mappings []NATMapping) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled {
		return ErrFakeNATDisabled
	}
	var errs []error
	for _, ipt := range r.nh.Enabled() {
		if err := ipt.ReplaceLive("nat", r.chainName, r.rules(ipt, mappings)); err != nil {
			errs = append(errs, fmt.Errorf("failed to replace translations: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (r *FakeNAT) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (r *FakeNAT) disable() error {
	if !r.enabled {
		return nil
	}
	r.enabled = false
	var errs []error
	for _, ipt := range r.nh.Enabled() {
		jumps := r.jumps(ipt)
		for _, chain := range fakeNATHooks {
			for _, jump := range jumps {
				errs = append(errs, ipt.Delete("nat", chain, jump...))
			}
		}
		errs = append(errs, ipt.RegisterChainDelete("nat", r.chainName))
		if hooks := r.activeRejectHooks(ipt); len(jumps) > 0 && len(hooks) > 0 {
			for _, chain := range hooks {
				errs = append(errs, ipt.Delete("filter", chain, "-j", r.chainName))
			}
			errs = append(errs, ipt.RegisterChainDelete("filter", r.chainName))
		}
		errs = append(errs, ipt.Commit())
	}
	return errors.Join(errs...)
}
