package netfilterTools

import (
	"fmt"
	"net"
	"net/netip"
	"slices"

	"magitrickle/utils/iptables"
)

// PolicyMarkMask masks the lower 28 bits of skb->mark / ct->mark used by Keenetic routing policies.
// Older KeeneticOS versions may use the upper 4 bits for QoS/internal flags, while Keenetic policy
// marks always live in the lower 28 bits (e.g. 0x0ffffd00..0x0fffff00, or 0 for default).
const PolicyMarkMask uint32 = 0x0fffffff

// PolicyTrafficMode describes how a Keenetic policy filter restricts MagiTrickle processing.
type PolicyTrafficMode int

const (
	// PolicyTrafficOff disables policy filtering completely (no gate or route connmark guards).
	PolicyTrafficOff PolicyTrafficMode = iota
	// PolicyTrafficAll processes all clients (e.g. exclude mode when the target policy is confirmed absent),
	// while still keeping local-address and route-connmark guards active.
	PolicyTrafficAll
	// PolicyTrafficNone closes MT scope completely (e.g. include mode with absent policy, or unresolved policy).
	PolicyTrafficNone
	// PolicyTrafficInclude processes only clients carrying PolicyScope.Mark.
	PolicyTrafficInclude
	// PolicyTrafficExclude skips clients carrying PolicyScope.Mark and processes everyone else.
	PolicyTrafficExclude
)

// PolicyScope is the resolved netfilter policy filter state applied to Router, PortRemap, and DNSQueue.
type PolicyScope struct {
	Mode PolicyTrafficMode
	Mark uint32
}

// Active reports whether policy filtering is enabled (even if currently allowing all or blocking all).
func (s PolicyScope) Active() bool {
	return s.Mode != PolicyTrafficOff
}

// policyMarkRule builds the iptables RETURN guard for scope.
// When connmark is true, matches ct->mark (used in mangle POSTROUTING for DNS replies);
// otherwise matches packet fwmark (used in mangle/nat PREROUTING).
func policyMarkRule(scope PolicyScope, connmark bool) ([]string, bool) {
	switch scope.Mode {
	case PolicyTrafficOff, PolicyTrafficAll:
		return nil, false
	case PolicyTrafficNone:
		return []string{"-j", "RETURN"}, true
	case PolicyTrafficInclude, PolicyTrafficExclude:
		module := "mark"
		if connmark {
			module = "connmark"
		}
		markExpr := fmt.Sprintf("0x%x/0x%x", scope.Mark&PolicyMarkMask, PolicyMarkMask)
		if scope.Mode == PolicyTrafficInclude {
			return []string{"-m", module, "!", "--mark", markExpr, "-j", "RETURN"}, true
		}
		return []string{"-m", module, "--mark", markExpr, "-j", "RETURN"}, true
	default:
		return []string{"-j", "RETURN"}, true
	}
}

// localAddrCIDRs returns sorted, deduplicated host CIDRs (/32 or /128) for all local router addresses
// of proto's address family. Avoiding xt_addrtype keeps compatibility with Keenetic kernels where
// xt_addrtype.ko is not loaded.
func localAddrCIDRs(proto iptables.Protocol, listAddrs func() ([]net.Addr, error)) ([]string, error) {
	if listAddrs == nil {
		listAddrs = net.InterfaceAddrs
	}
	addrs, err := listAddrs()
	if err != nil {
		return nil, fmt.Errorf("failed to list local interface addresses: %w", err)
	}

	wantV4 := proto == iptables.ProtocolIPv4
	seen := make(map[netip.Addr]struct{}, len(addrs))
	out := make([]string, 0, len(addrs))
	for _, raw := range addrs {
		var ip net.IP
		switch a := raw.(type) {
		case *net.IPNet:
			ip = a.IP
		case *net.IPAddr:
			ip = a.IP
		default:
			continue
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if addr.Is4() != wantV4 {
			continue
		}
		if _, dup := seen[addr]; dup {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()).String())
	}
	slices.Sort(out)
	return out, nil
}
