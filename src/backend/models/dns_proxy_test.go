package models

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeDNSProxyInterception(t *testing.T) {
	got, err := NormalizeDNSProxyInterception(DNSProxyInterceptionSettings{InterceptAll: true, InterceptExclude: []string{
		"192.0.2.129/24", "2001:0DB8::f/64", "192.0.2.1/32", "::ffff:192.0.2.1/128", "192.0.2.1",
	}})
	want := []string{"192.0.2.0/24", "192.0.2.1", "2001:db8::/64", "::ffff:192.0.2.1"}
	if err != nil || !got.InterceptAll || !reflect.DeepEqual(got.InterceptExclude, want) {
		t.Fatalf("normalize = %+v, %v; want %v", got, err, want)
	}
	for _, source := range []string{"", "dns.local", "192.0.2.1 ", "[::1]", "fe80::1%br0", "192.0.2.1/33", "::/129", "192.0.2.1/024", "::/+64", "192.000.2.1", "\t::1", strings.Repeat("1", 50)} {
		t.Run(source, func(t *testing.T) {
			if _, err := NormalizeDNSProxyInterception(DNSProxyInterceptionSettings{InterceptExclude: []string{source}}); err == nil {
				t.Fatalf("accepted %q", source)
			}
		})
	}
	tooMany := make([]string, MaxDNSInterceptExclusions+1)
	for i := range tooMany {
		tooMany[i] = "192.0.2.1"
	}
	if _, err := NormalizeDNSProxyInterception(DNSProxyInterceptionSettings{InterceptExclude: tooMany}); err == nil {
		t.Fatal("count limit must apply before deduplication")
	}
	empty, err := NormalizeDNSProxyInterception(DNSProxyInterceptionSettings{})
	if err != nil || empty.InterceptExclude == nil {
		t.Fatal("empty exclusions must serialize as []")
	}
}

func TestDNSProxyInterceptionActiveValidation(t *testing.T) {
	base := AppConfig{Link: []string{"br0"}, DNSProxy: AppConfigDNSProxy{InterceptAll: true, Host: AppConfigDNSProxyServer{Address: "[::]", Port: 3553}}}
	for _, mode := range []string{"", DNSModeAuto, DNSModeProxy} {
		c := base
		c.DNSProxy.Mode = mode
		if !DNSProxyInterceptActive(c.DNSProxy) || ValidateDNSProxyInterception(&c) != nil {
			t.Fatalf("mode %q", mode)
		}
	}
	for _, mode := range []string{DNSModeProxy, DNSModeNFQueue} {
		c := base
		c.DNSProxy.Mode = mode
		c.DNSProxy.Host.Address = "127.0.0.1"
		if got := ValidateDNSProxyInterception(&c); (got == nil) != (mode == DNSModeNFQueue) {
			t.Fatalf("host validation mode=%s err=%v", mode, got)
		}
		c.DNSProxy.DisableRemap53 = true
		if DNSProxyInterceptActive(c.DNSProxy) || ValidateDNSProxyInterception(&c) != nil {
			t.Fatal("disabled remap must preserve dormant settings")
		}
	}
	c := base
	c.DNSProxy.Host.Address = "0.0.0.0"
	if ValidateDNSProxyInterception(&c) == nil {
		t.Fatal("accepted IPv4-only listener with IPv6 redirect")
	}
	c.Netfilter.DisableIPv6 = true
	if err := ValidateDNSProxyInterception(&c); err != nil {
		t.Fatal(err)
	}
	for _, links := range [][]string{nil, {"br+"}, {"eth0\n-j ACCEPT"}, {""}, {strings.Repeat("a", 16)}} {
		c := base
		c.Link = links
		if ValidateDNSProxyInterception(&c) == nil {
			t.Fatalf("accepted interfaces %v", links)
		}
	}
}
