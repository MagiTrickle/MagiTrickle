package models

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// DNSProxyInterceptionSettings controls ordinary UDP/TCP DNS on configured links.
// Exclusions are client source addresses, not destination resolvers or routing exceptions.
type DNSProxyInterceptionSettings struct {
	InterceptAll     bool     `json:"interceptAll"`
	InterceptExclude []string `json:"interceptExclude"`
}

const MaxDNSInterceptExclusions = 128

func NormalizeDNSProxyInterception(s DNSProxyInterceptionSettings) (DNSProxyInterceptionSettings, error) {
	if len(s.InterceptExclude) > MaxDNSInterceptExclusions {
		return s, fmt.Errorf("app.dnsProxy.interceptExclude accepts at most %d sources", MaxDNSInterceptExclusions)
	}
	out := make([]string, 0, len(s.InterceptExclude))
	for _, value := range s.InterceptExclude {
		if len(value) == 0 || len(value) > 49 || strings.ContainsAny(value, " \t\r\n%[]") {
			return s, fmt.Errorf("app.dnsProxy.interceptExclude: %q must be an IPv4/IPv6 address or CIDR", value)
		}
		if strings.Contains(value, "/") {
			_, bits, _ := strings.Cut(value, "/")
			if len(bits) == 0 || (len(bits) > 1 && bits[0] == '0') {
				return s, fmt.Errorf("app.dnsProxy.interceptExclude: invalid prefix %q", value)
			}
			for _, b := range bits {
				if b < '0' || b > '9' {
					return s, fmt.Errorf("app.dnsProxy.interceptExclude: invalid prefix %q", value)
				}
			}
			prefix, err := netip.ParsePrefix(value)
			if err != nil {
				return s, fmt.Errorf("app.dnsProxy.interceptExclude: %w", err)
			}
			prefix = prefix.Masked()
			if prefix.Bits() == prefix.Addr().BitLen() {
				out = append(out, prefix.Addr().String())
			} else {
				out = append(out, prefix.String())
			}
		} else {
			addr, err := netip.ParseAddr(value)
			if err != nil || addr.Zone() != "" {
				return s, fmt.Errorf("app.dnsProxy.interceptExclude: invalid address %q", value)
			}
			out = append(out, addr.String())
		}
	}
	slices.Sort(out)
	s.InterceptExclude = slices.Compact(out)
	return s, nil
}

// DNSProxyInterceptActive is independent of kernel availability: auto opts into proxy
// when interceptAll is requested, while explicit NFQUEUE keeps the setting dormant.
func DNSProxyInterceptActive(c AppConfigDNSProxy) bool {
	return c.InterceptAll && !c.DisableRemap53 && c.Mode != DNSModeNFQueue
}

func ValidateDNSProxyInterception(c *AppConfig) error {
	if !DNSProxyInterceptActive(c.DNSProxy) {
		return nil
	}
	switch c.DNSProxy.Host.Address {
	case "::", "[::]":
	case "0.0.0.0":
		if !c.Netfilter.DisableIPv6 {
			return fmt.Errorf("app.dnsProxy.interceptAll with IPv6 requires app.dnsProxy.host.address [::]")
		}
	default:
		return fmt.Errorf("app.dnsProxy.interceptAll requires wildcard app.dnsProxy.host.address [::] (or 0.0.0.0 with IPv6 disabled)")
	}
	if c.DNSProxy.Host.Port == 0 {
		return fmt.Errorf("app.dnsProxy.interceptAll requires a nonzero proxy port")
	}
	if len(c.Link) == 0 {
		return fmt.Errorf("app.dnsProxy.interceptAll requires at least one app.link interface")
	}
	for _, link := range c.Link {
		valid := len(link) > 0 && len(link) <= 15
		for _, char := range link {
			if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || strings.ContainsRune("_.:-", char)) {
				valid = false
			}
		}
		if !valid {
			return fmt.Errorf("app.link: %q is not an exact incoming interface name for DNS interception", link)
		}
	}
	return nil
}

type DNSProxyEndpoint struct {
	Address string `json:"address"`
	Port    uint16 `json:"port"`
}

type DNSProxyContext struct {
	Mode           string           `json:"mode"`
	DisableRemap53 bool             `json:"disableRemap53"`
	Link           []string         `json:"link"`
	Host           DNSProxyEndpoint `json:"host"`
	Upstream       DNSProxyEndpoint `json:"upstream"`
}

type DNSProxyRuntime struct {
	Mode string `json:"mode"`
}

type DNSProxyStatus struct {
	Settings DNSProxyInterceptionSettings `json:"settings"`
	Revision string                       `json:"revision"`
	Context  DNSProxyContext              `json:"context"`
	Runtime  DNSProxyRuntime              `json:"runtime"`
}
