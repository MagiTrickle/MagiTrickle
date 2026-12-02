package netfilterTools

import (
	"errors"
	"fmt"
	"strconv"
	"sync"

	"magitrickle/utils/iptables"
)

// DNSQueue отправляет в NFQUEUE (mangle POSTROUTING) DNS-ответы (UDP/TCP с порта 53), уходящие через любой интерфейс,
// кроме lo: клиенты есть не только в Link (гостевые сети, VPN-серверы), а ответы через lo — запросы самого роутера.
// С --queue-bypass пакеты идут мимо очереди без слушателя. Переход ставится в конец цепочки, чтобы правила ndm (TTL, IPsec) тоже применились.
type DNSQueue struct {
	// locker защищает enabled.
	locker  sync.Mutex
	enabled bool

	chainName string
	queueNum  uint16
	nh        *Helper
}

func (nh *Helper) DNSQueue(name string, queueNum uint16) *DNSQueue {
	return &DNSQueue{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		queueNum:  queueNum,
	}
}

func (r *DNSQueue) rules() [][]string {
	var rules [][]string
	for _, proto := range []string{"udp", "tcp"} {
		rules = append(rules, []string{
			"!", "-o", "lo", "-p", proto, "--sport", "53",
			"-j", "NFQUEUE", "--queue-num", strconv.Itoa(int(r.queueNum)), "--queue-bypass",
		})
	}
	return rules
}

func (r *DNSQueue) insertIPTablesRules(ipt *iptables.IPTables) error {
	if err := ipt.SetChain("mangle", r.chainName, r.rules()); err != nil {
		return fmt.Errorf("failed to create chain: %w", err)
	}
	if err := ipt.Append("mangle", "POSTROUTING", "-j", r.chainName); err != nil {
		return fmt.Errorf("failed to link chain: %w", err)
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
	for _, ipt := range r.nh.iptables() {
		if err := r.insertIPTablesRules(ipt); err != nil {
			_ = r.disable()
			return err
		}
	}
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
	for _, ipt := range r.nh.iptables() {
		errs = append(errs, r.deleteIPTablesRules(ipt))
	}
	return errors.Join(errs...)
}
