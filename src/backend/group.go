package magitrickle

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"magitrickle/internal/dnsttl"
	"magitrickle/internal/observability"
	"magitrickle/models"
	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
)

type Group struct {
	*models.Group

	enabled atomic.Bool
	locker  sync.RWMutex

	app         *App
	ipset       *netfilterTools.IPSet
	ipsetToLink *netfilterTools.IPSetToLink
	ruleIndex   groupRuleIndex
}

type groupRuleIndex struct {
	exactDomains map[string]struct{}
	namespaces   []string
	wildcard     []*models.Rule
	regex        []*models.Rule
	fallback     []*models.Rule
}

func (g *Group) Enabled() bool {
	return g.enabled.Load()
}

func NewGroup(group *models.Group, app *App) (*Group, error) {
	clonedGroup := cloneGroupModel(group)
	g := &Group{
		Group: clonedGroup,
		app:   app,
	}
	g.rebuildRuleIndexLocked(clonedGroup.Rules)
	return g, nil
}

func (g *Group) Model() *models.Group {
	g.locker.RLock()
	defer g.locker.RUnlock()
	return cloneGroupModel(g.Group)
}

func cloneRuleModel(rule *models.Rule) *models.Rule {
	if rule == nil {
		return nil
	}

	return &models.Rule{
		ID:     rule.ID,
		Name:   rule.Name,
		Type:   rule.Type,
		Rule:   rule.Rule,
		Enable: rule.Enable,
	}
}

func cloneRules(rules []*models.Rule) []*models.Rule {
	out := make([]*models.Rule, len(rules))
	for i, rule := range rules {
		out[i] = cloneRuleModel(rule)
	}
	return out
}

func cloneGroupModel(group *models.Group) *models.Group {
	if group == nil {
		return nil
	}

	return &models.Group{
		ID:        group.ID,
		Name:      group.Name,
		Color:     group.Color,
		Interface: group.Interface,
		Enable:    group.Enable,
		Rules:     cloneRules(group.Rules),
	}
}

func buildGroupRuleIndex(rules []*models.Rule) groupRuleIndex {
	idx := groupRuleIndex{
		exactDomains: make(map[string]struct{}),
	}
	for _, rule := range rules {
		if rule == nil || !rule.IsEnabled() {
			continue
		}

		switch rule.Type {
		case models.RuleTypeDomain:
			idx.exactDomains[rule.Rule] = struct{}{}
		case models.RuleTypeNamespace:
			idx.namespaces = append(idx.namespaces, rule.Rule)
		case models.RuleTypeWildcard:
			idx.wildcard = append(idx.wildcard, rule)
		case models.RuleTypeRegEx:
			idx.regex = append(idx.regex, rule)
		default:
			idx.fallback = append(idx.fallback, rule)
		}
	}

	return idx
}

func namespaceRuleMatch(domainName string, namespace string) bool {
	if domainName == namespace {
		return true
	}

	ruleLen := len(namespace)
	domainLen := len(domainName)
	if domainLen < ruleLen+1 {
		return false
	}
	return domainName[domainLen-ruleLen-1] == '.' && domainName[domainLen-ruleLen:] == namespace
}

func (g *Group) rebuildRuleIndexLocked(rules []*models.Rule) {
	g.ruleIndex = buildGroupRuleIndex(rules)
}

func (g *Group) RulesSnapshot() []*models.Rule {
	g.locker.RLock()
	defer g.locker.RUnlock()

	rules := make([]*models.Rule, len(g.Group.Rules))
	copy(rules, g.Group.Rules)
	return rules
}

func (g *Group) ReplaceRules(rules []*models.Rule) {
	g.locker.Lock()
	defer g.locker.Unlock()
	g.Group.Rules = cloneRules(rules)
	g.rebuildRuleIndexLocked(g.Group.Rules)
}

func (g *Group) AppendRule(rule *models.Rule) {
	g.locker.Lock()
	defer g.locker.Unlock()
	g.Group.Rules = append(g.Group.Rules, cloneRuleModel(rule))
	g.rebuildRuleIndexLocked(g.Group.Rules)
}

func (g *Group) UpdateRule(ruleIdx int, rule *models.Rule) {
	g.locker.Lock()
	defer g.locker.Unlock()
	if ruleIdx < 0 || ruleIdx >= len(g.Group.Rules) {
		return
	}
	g.Group.Rules[ruleIdx] = cloneRuleModel(rule)
	g.rebuildRuleIndexLocked(g.Group.Rules)
}

func (g *Group) DeleteRule(ruleIdx int) {
	g.locker.Lock()
	defer g.locker.Unlock()
	if ruleIdx < 0 || ruleIdx >= len(g.Group.Rules) {
		return
	}
	g.Group.Rules = append(g.Group.Rules[:ruleIdx], g.Group.Rules[ruleIdx+1:]...)
	g.rebuildRuleIndexLocked(g.Group.Rules)
}

func (g *Group) ReplaceModel(model *models.Group) {
	g.locker.Lock()
	defer g.locker.Unlock()
	g.Group = cloneGroupModel(model)
	g.rebuildRuleIndexLocked(g.Group.Rules)
}

func (g *Group) MatchAnyDomain(domainNames []string) (string, bool) {
	start := time.Now()
	defer func() {
		observability.ObserveRuleMatchDuration(time.Since(start))
	}()

	g.locker.RLock()
	idx := g.ruleIndex
	g.locker.RUnlock()

	for _, domainName := range domainNames {
		if _, ok := idx.exactDomains[domainName]; ok {
			return domainName, true
		}

		for _, namespace := range idx.namespaces {
			if namespaceRuleMatch(domainName, namespace) {
				return domainName, true
			}
		}

		for _, rule := range idx.wildcard {
			if rule.IsMatch(domainName) {
				return domainName, true
			}
		}

		for _, rule := range idx.regex {
			if rule.IsMatch(domainName) {
				return domainName, true
			}
		}

		for _, rule := range idx.fallback {
			if rule.IsMatch(domainName) {
				return domainName, true
			}
		}
	}

	return "", false
}

func (g *Group) addIPv4Subnet(subnet netfilterTools.IPv4Subnet, ttl netfilterTools.IPSetTimeout) error {
	return g.ipset.AddIPv4Subnet(subnet, ttl)
}

func (g *Group) AddIPv4Subnet(subnet netfilterTools.IPv4Subnet, ttl netfilterTools.IPSetTimeout) error {
	g.locker.Lock()
	defer g.locker.Unlock()
	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.addIPv4Subnet(subnet, ttl)
}

func (g *Group) addIPv6Subnet(subnet netfilterTools.IPv6Subnet, ttl netfilterTools.IPSetTimeout) error {
	return g.ipset.AddIPv6Subnet(subnet, ttl)
}

func (g *Group) AddIPv6Subnet(subnet netfilterTools.IPv6Subnet, ttl netfilterTools.IPSetTimeout) error {
	g.locker.Lock()
	defer g.locker.Unlock()
	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.addIPv6Subnet(subnet, ttl)
}

func (g *Group) delIPv4Subnet(subnet netfilterTools.IPv4Subnet) error {
	return g.ipset.DelIPv4Subnet(subnet)
}

func (g *Group) DelIPv4Subnet(subnet netfilterTools.IPv4Subnet) error {
	g.locker.Lock()
	defer g.locker.Unlock()
	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.delIPv4Subnet(subnet)
}

func (g *Group) delIPv6Subnet(subnet netfilterTools.IPv6Subnet) error {
	return g.ipset.DelIPv6Subnet(subnet)
}

func (g *Group) DelIPv6Subnet(subnet netfilterTools.IPv6Subnet) error {
	g.locker.Lock()
	defer g.locker.Unlock()
	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.delIPv6Subnet(subnet)
}

func (g *Group) listIPv4Subnets() (map[netfilterTools.IPv4Subnet]netfilterTools.IPSetTimeout, error) {
	return g.ipset.ListIPv4Subnets()
}

func (g *Group) ListIPv4Subnets() (map[netfilterTools.IPv4Subnet]netfilterTools.IPSetTimeout, error) {
	g.locker.RLock()
	defer g.locker.RUnlock()
	if !g.Enabled() {
		return nil, nil
	}

	if !g.Group.Enable {
		return nil, nil
	}

	return g.listIPv4Subnets()
}

func (g *Group) listIPv6Subnets() (map[netfilterTools.IPv6Subnet]netfilterTools.IPSetTimeout, error) {
	return g.ipset.ListIPv6Subnets()
}

func (g *Group) ListIPv6Subnets() (map[netfilterTools.IPv6Subnet]netfilterTools.IPSetTimeout, error) {
	g.locker.RLock()
	defer g.locker.RUnlock()
	if !g.Enabled() {
		return nil, nil
	}

	if !g.Group.Enable {
		return nil, nil
	}

	return g.listIPv6Subnets()
}

func (g *Group) enable() error {
	if !g.enabled.CompareAndSwap(false, true) {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	ipset := g.app.nfHelper.IPSet(g.ID.String())
	ipsetToLink := g.app.nfHelper.IPSetToLink(g.ID.String(), g.Interface, ipset)
	if err := ipsetToLink.ClearIfDisabled(); err != nil {
		return fmt.Errorf("failed to clear iptables: %w", err)
	}

	if err := ipset.Enable(); err != nil {
		return fmt.Errorf("failed to initialize ipset: %w", err)
	}
	g.ipset = ipset

	if err := ipsetToLink.Enable(); err != nil {
		return fmt.Errorf("failed to link ipset to interface: %w", err)
	}
	g.ipsetToLink = ipsetToLink

	return nil
}

func (g *Group) Enable() error {
	g.locker.Lock()
	defer g.locker.Unlock()
	if err := g.enable(); err != nil {
		_ = g.disable()
		return err
	}
	return nil
}

func (g *Group) disable() error {
	if !g.Enabled() {
		return nil
	}
	defer g.enabled.Store(false)

	if !g.Group.Enable {
		return nil
	}

	var errs []error
	errs = append(errs, func() error {
		if g.ipsetToLink == nil {
			return nil
		}
		if err := g.ipsetToLink.Disable(); err != nil {
			return fmt.Errorf("failed to unlink ipset from interface: %w", err)
		}
		g.ipsetToLink = nil
		return nil
	}())
	errs = append(errs, func() error {
		if g.ipset == nil {
			return nil
		}
		if err := g.ipset.Disable(); err != nil {
			return fmt.Errorf("failed to destroy ipset: %w", err)
		}
		g.ipset = nil
		return nil
	}())
	return errors.Join(errs...)
}

func (g *Group) Disable() error {
	g.locker.Lock()
	defer g.locker.Unlock()
	return g.disable()
}

func (g *Group) sync() error {
	now := time.Now()
	maxDynamicTTL := g.app.Config().Netfilter.IPSet.MaxDynamicTTLSeconds
	newIPv4SubnetList := make(map[netfilterTools.IPv4Subnet]netfilterTools.IPSetTimeout)
	newIPv6SubnetList := make(map[netfilterTools.IPv6Subnet]netfilterTools.IPSetTimeout)
	knownDomains := g.app.recordsCache.ListKnownDomains()
	for _, domain := range g.Rules {
		if !domain.IsEnabled() {
			continue
		}
		switch domain.Type {
		case models.RuleTypeSubnet:
			ip, ipNet, err := net.ParseCIDR(domain.Rule)
			if err != nil {
				ip = net.ParseIP(domain.Rule)
				if ip == nil {
					continue
				}

				ip = ip.To4()
				if ip == nil {
					continue
				}

				ipNet = &net.IPNet{
					IP:   ip,
					Mask: net.CIDRMask(32, 32),
				}
			}

			ones, bits := ipNet.Mask.Size()
			if bits != 32 || ones > 32 {
				continue
			}

			var addr [4]byte
			copy(addr[:], ipNet.IP.Mask(ipNet.Mask).To4())
			cidr := uint8(ones)

			if addr == ([4]byte{}) && cidr == 0 {
				// TODO: Fix (remove dirty hack) after resolving https://github.com/vishvananda/netlink/issues/1091
				newIPv4SubnetList[netfilterTools.IPv4Subnet{
					Address: [4]byte{0x00},
					CIDR:    1,
				}] = nil
				newIPv4SubnetList[netfilterTools.IPv4Subnet{
					Address: [4]byte{0x80},
					CIDR:    1,
				}] = nil
			} else {
				newIPv4SubnetList[netfilterTools.IPv4Subnet{
					Address: addr,
					CIDR:    cidr,
				}] = nil
			}

		case models.RuleTypeSubnet6:
			ip, ipNet, err := net.ParseCIDR(domain.Rule)
			if err != nil {
				ip = net.ParseIP(domain.Rule)
				if ip == nil {
					continue
				}

				ip = ip.To16()
				if ip == nil {
					continue
				}

				ipNet = &net.IPNet{
					IP:   ip,
					Mask: net.CIDRMask(128, 128),
				}
			}

			ones, bits := ipNet.Mask.Size()
			if bits != 128 || ones > 128 {
				continue
			}

			var addr [16]byte
			copy(addr[:], ipNet.IP.Mask(ipNet.Mask).To16())
			cidr := uint8(ones)

			if addr == ([16]byte{}) && cidr == 0 {
				newIPv6SubnetList[netfilterTools.IPv6Subnet{
					Address: [16]byte{0x00},
					CIDR:    1,
				}] = nil
				newIPv6SubnetList[netfilterTools.IPv6Subnet{
					Address: [16]byte{0x80},
					CIDR:    1,
				}] = nil
			} else {
				newIPv6SubnetList[netfilterTools.IPv6Subnet{
					Address: addr,
					CIDR:    cidr,
				}] = nil
			}

		default:
			for _, domainName := range knownDomains {
				if !domain.IsMatch(domainName) {
					continue
				}
				domainAddresses := g.app.recordsCache.GetAddresses(domainName)
				for _, address := range domainAddresses {
					ttl, ok := dnsttl.NormalizeFromDuration(address.Deadline.Sub(now), maxDynamicTTL)
					if !ok {
						continue
					}
					if len(address.Address) == net.IPv4len {
						subnet := netfilterTools.IPv4Subnet{Address: [4]byte(address.Address)}
						if oldTTL, exists := newIPv4SubnetList[subnet]; !exists || (oldTTL != nil && ttl > *oldTTL) {
							newIPv4SubnetList[subnet] = netfilterTools.NewIPSetTimeout(ttl)
						}
					} else if len(address.Address) == net.IPv6len {
						subnet := netfilterTools.IPv6Subnet{Address: [16]byte(address.Address)}
						if oldTTL, exists := newIPv6SubnetList[subnet]; !exists || (oldTTL != nil && ttl > *oldTTL) {
							newIPv6SubnetList[subnet] = netfilterTools.NewIPSetTimeout(ttl)
						}
					}
				}
			}
		}
	}

	oldIPv4SubnetList, err := g.listIPv4Subnets()
	if err != nil {
		return fmt.Errorf("failed to get old ipset list: %w", err)
	}
	for subnet, newTTL := range newIPv4SubnetList {
		if oldTTL, ok := oldIPv4SubnetList[subnet]; ok {
			if oldTTL == nil || (newTTL != nil && *newTTL < *oldTTL) {
				continue
			}
		}

		if err := g.addIPv4Subnet(subnet, newTTL); err != nil {
			log.Error().
				Err(err).
				Str("subnet", subnet.String()).
				Msg("failed to add subnet")
		} else {
			log.Debug().
				Str("subnet", subnet.String()).
				Msg("added subnet")
		}
	}
	for subnet := range oldIPv4SubnetList {
		if _, ok := newIPv4SubnetList[subnet]; ok {
			continue
		}

		if err := g.delIPv4Subnet(subnet); err != nil {
			log.Error().
				Err(err).
				Str("subnet", subnet.String()).
				Msg("failed to delete subnet")
		} else {
			log.Debug().
				Str("subnet", subnet.String()).
				Msg("deleted subnet")
		}
	}

	oldIPv6SubnetList, err := g.listIPv6Subnets()
	if err != nil {
		return fmt.Errorf("failed to get old ipset list: %w", err)
	}
	for subnet, newTTL := range newIPv6SubnetList {
		if oldTTL, ok := oldIPv6SubnetList[subnet]; ok {
			if oldTTL == nil || (newTTL != nil && *newTTL < *oldTTL) {
				continue
			}
		}

		if err := g.addIPv6Subnet(subnet, newTTL); err != nil {
			log.Error().
				Err(err).
				Str("subnet", subnet.String()).
				Msg("failed to add subnet")
		} else {
			log.Debug().
				Str("subnet", subnet.String()).
				Msg("added subnet")
		}
	}
	for subnet := range oldIPv6SubnetList {
		if _, ok := newIPv6SubnetList[subnet]; ok {
			continue
		}

		if err := g.delIPv6Subnet(subnet); err != nil {
			log.Error().
				Err(err).
				Str("subnet", subnet.String()).
				Msg("failed to delete subnet")
		} else {
			log.Debug().
				Str("subnet", subnet.String()).
				Msg("deleted subnet")
		}
	}

	return nil
}

func (g *Group) Sync() error {
	g.locker.Lock()
	defer g.locker.Unlock()

	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.sync()
}

func (g *Group) LinkUpdateHook(event netlink.LinkUpdate) error {
	g.locker.Lock()
	defer g.locker.Unlock()

	if !g.Enabled() {
		return nil
	}

	if !g.Group.Enable {
		return nil
	}

	return g.ipsetToLink.LinkUpdateHook(event)
}
