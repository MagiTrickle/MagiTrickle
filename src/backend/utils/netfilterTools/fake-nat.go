package netfilterTools

import (
	"errors"
	"fmt"
	"net/netip"
	"sync"

	"magitrickle/utils/iptables"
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
	if err := ipt.Commit(); err != nil {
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
		if err := ipt.SetChain("nat", r.chainName, r.rules(ipt, mappings)); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := ipt.Commit(); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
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
		for _, chain := range fakeNATHooks {
			for _, jump := range r.jumps(ipt) {
				errs = append(errs, ipt.Delete("nat", chain, jump...))
			}
		}
		errs = append(errs, ipt.RegisterChainDelete("nat", r.chainName), ipt.Commit())
	}
	return errors.Join(errs...)
}
