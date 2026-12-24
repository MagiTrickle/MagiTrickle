package netfilterTools

import (
	"net/netip"
	"slices"

	"magitrickle/utils/iptables"
)

// DNSIntercept is empty for legacy router-address-only interception. Source
// exclusions include the resolved upstream and explicit local DNS servers.
type DNSIntercept struct {
	Links   []string
	Sources []string
}

func (d DNSIntercept) clone() DNSIntercept {
	return DNSIntercept{Links: slices.Clone(d.Links), Sources: slices.Clone(d.Sources)}
}

func (d DNSIntercept) equal(other DNSIntercept) bool {
	return slices.Equal(d.Links, other.Links) && slices.Equal(d.Sources, other.Sources)
}

func (d DNSIntercept) active() bool { return len(d.Links) != 0 }

func (d DNSIntercept) sources(proto iptables.Protocol, jump, target string) [][]string {
	var rules [][]string
	for _, source := range d.Sources {
		addr, err := netip.ParseAddr(source)
		if err != nil {
			prefix, prefixErr := netip.ParsePrefix(source)
			if prefixErr != nil {
				continue // validated before constructing DNSIntercept
			}
			addr = prefix.Addr()
		}
		if (proto == iptables.ProtocolIPv4) == addr.Is4() {
			rules = append(rules, []string{"-s", source, jump, target})
		}
	}
	return rules
}

func (d DNSIntercept) candidates(target ...string) [][]string {
	var rules [][]string
	for _, link := range d.Links {
		if link == "lo" {
			continue
		}
		for _, protocol := range []string{"udp", "tcp"} {
			rule := []string{"-i", link, "-p", protocol, "--dport", "53", "-j"}
			rules = append(rules, append(rule, target...))
		}
	}
	return rules
}
