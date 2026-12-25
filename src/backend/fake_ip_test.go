package magitrickle

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/routing"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/fakeIP"
	"magitrickle/utils/intID"
	"magitrickle/utils/netfilterTools"

	"github.com/miekg/dns"
)

type noNAT struct{}

func (noNAT) Add([]netfilterTools.NATMapping) error { return nil }
func (noNAT) Set([]netfilterTools.NATMapping) error { return nil }

// setRouter запоминает адреса, попавшие в каждый маршрут.
type setRouter struct{ routes map[string]*setRoute }

type setRoute struct {
	name string
	ips  []string
}

func (r *setRoute) AddIPv4Subnet(s netfilterTools.IPv4Subnet, _ netfilterTools.IPSetTimeout) error {
	r.ips = append(r.ips, s.String())
	return nil
}

func (r *setRoute) AddIPv6Subnet(s netfilterTools.IPv6Subnet, _ netfilterTools.IPSetTimeout) error {
	r.ips = append(r.ips, netip.AddrFrom16(s.Address).String())
	return nil
}

func (r *setRouter) Prepare(specs []netfilterTools.RouteSpec, refill map[string]bool) ([]routing.Route, error) {
	out := make([]routing.Route, len(specs))
	for i, spec := range specs {
		if r.routes[spec.Name] == nil || refill[spec.Name] {
			r.routes[spec.Name] = &setRoute{name: spec.Name}
		}
		out[i] = r.routes[spec.Name]
	}
	return out, nil
}

func (r *setRouter) Commit([]routing.Route) error { return nil }

func (r *setRouter) has(id byte, ip string) bool {
	return slices.Contains(r.routes[intID.ID{0, 0, 0, id}.String()].ips, ip)
}

func fakeIPApp(t *testing.T, cfg models.AppConfigFakeIP) (*App, *setRouter) {
	t.Helper()
	a := queueApp(t, func(c *models.AppConfig) {
		c.DNSProxy.FakeIP = cfg
		c.DNSProxy.DisableDropAAAA = true
	})
	a.fakeIP = fakeIP.New([]netip.Prefix{netip.MustParsePrefix("198.19.0.0/16"), netip.MustParsePrefix("2001:2::/112")}, noNAT{})
	router := &setRouter{routes: make(map[string]*setRoute)}
	a.routing.Store(routing.New(router, a.recordsCache))
	return a, router
}

func fakeIPGroup(id byte, ruleType string, rules ...string) *models.Group {
	group := &models.Group{ID: intID.ID{0, 0, 0, id}, Interface: "tun", Enable: true, Priority: models.DefaultGroupPriority}
	for i, rule := range rules {
		group.Rules = append(group.Rules, &models.Rule{ID: intID.ID{1, 0, 0, byte(i)}, Type: ruleType, Rule: rule, Enable: true})
	}
	return group
}

// response собирает ответ: "a.test CNAME b.test" или "b.test A 192.0.2.1".
func response(t *testing.T, name string, qtype uint16, records ...string) dns.Msg {
	t.Helper()
	var m dns.Msg
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.Response = true
	for _, record := range records {
		rr, err := dns.NewRR(record)
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := rr.(*dns.A); ok {
			a.A = a.A.To4()
		}
		m.Answer = append(m.Answer, rr)
	}
	return m
}

// ask проводит ответ через хук и возвращает адреса, которые получит клиент.
func ask(t *testing.T, a *App, msg dns.Msg) []string {
	t.Helper()
	original := msg.String()
	reply := a.dnsQueueHook(nil, &msg, "udp", true)
	if msg.String() != original {
		t.Error("the intercepted message itself was modified")
	}
	if reply == nil {
		reply = &msg
	}
	var ips []string
	for _, rr := range reply.Answer {
		if addr, ok := recordAddr(rr); ok {
			ips = append(ips, addr.String())
		}
	}
	return ips
}

func inPool(ip string) bool {
	addr := netip.MustParseAddr(ip)
	return netip.MustParsePrefix("198.19.0.0/16").Contains(addr) || netip.MustParsePrefix("2001:2::/112").Contains(addr)
}

// Главный случай: два домена указывают через CNAME на одно имя CDN с одним адресом, а маршрутизируется один.
func TestFakeIPSeparatesDomainsBehindOneCDN(t *testing.T) {
	for _, mode := range []string{models.FakeIPModeAll, models.FakeIPModeRouted} {
		t.Run(mode, func(t *testing.T) {
			a, router := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: mode})
			if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeDomain, "a.test")); err != nil {
				t.Fatal(err)
			}
			routed := ask(t, a, response(t, "a.test", dns.TypeA, "a.test. 300 IN CNAME cdn.test.", "cdn.test. 300 IN A 192.0.2.1"))
			other := ask(t, a, response(t, "b.test", dns.TypeA, "b.test. 300 IN CNAME cdn.test.", "cdn.test. 300 IN A 192.0.2.1"))

			if len(routed) != 1 || !inPool(routed[0]) || !router.has(1, routed[0]) {
				t.Errorf("routed domain: answer %v, route %v", routed, router.routes)
			}
			if len(other) != 1 || inPool(other[0]) != (mode == models.FakeIPModeAll) || router.has(1, other[0]) {
				t.Errorf("other domain: answer %v, route %v", other, router.routes)
			}
			if router.has(1, "192.0.2.1") {
				t.Error("the shared real address is routed")
			}

			// Правило, добавленное позже, берёт адрес из кэша — и только своего домена.
			if err := a.AddGroup(fakeIPGroup(2, models.RuleTypeDomain, "b.test")); err != nil {
				t.Fatal(err)
			}
			if !router.has(2, other[0]) || router.has(2, routed[0]) {
				t.Errorf("group added later: %v", router.routes[intID.ID{0, 0, 0, 2}.String()])
			}
			// Правило на само имя CDN относится к обоим.
			if err := a.AddGroup(fakeIPGroup(3, models.RuleTypeDomain, "cdn.test")); err != nil {
				t.Fatal(err)
			}
			if !router.has(3, other[0]) || !router.has(3, routed[0]) {
				t.Errorf("group for the CNAME target: %v", router.routes[intID.ID{0, 0, 0, 3}.String()])
			}
		})
	}
}

// В пакетах клиента настоящего адреса нет, поэтому subnet-правило должно направить подменный.
func TestFakeIPFollowsSubnetRules(t *testing.T) {
	a, router := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeAll})
	if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeSubnet, "192.0.2.0/24")); err != nil {
		t.Fatal(err)
	}
	inside := ask(t, a, response(t, "in.test", dns.TypeA, "in.test. 300 IN A 192.0.2.1"))
	outside := ask(t, a, response(t, "out.test", dns.TypeA, "out.test. 300 IN A 198.51.100.1"))
	if !router.has(1, inside[0]) || router.has(1, outside[0]) {
		t.Errorf("inside %v, outside %v, route %v", inside, outside, router.routes)
	}
	if err := a.AddGroup(fakeIPGroup(2, models.RuleTypeSubnet, "198.51.100.0/24")); err != nil {
		t.Fatal(err)
	}
	if !router.has(2, outside[0]) || router.has(2, inside[0]) {
		t.Errorf("group added later: %v", router.routes[intID.ID{0, 0, 0, 2}.String()])
	}

	b, _ := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeRouted})
	b.dnsJournal = dnsJournal.New(10, 0)
	_, unsubscribe, err := b.dnsJournal.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if err := b.AddGroup(fakeIPGroup(1, models.RuleTypeSubnet, "192.0.2.0/24")); err != nil {
		t.Fatal(err)
	}
	got := ask(t, b, response(t, "in.test", dns.TypeA, "in.test. 300 IN A 192.0.2.1"))
	if !inPool(got[0]) {
		t.Errorf("mode routed ignores subnet rules: %v", got)
	}
	entries := b.dnsJournal.Since(0)
	if len(entries) != 1 || len(entries[0].Matches) != 1 || entries[0].Matches[0].Rule != "192.0.2.0/24" || entries[0].Matches[0].Domain != "192.0.2.1" {
		t.Errorf("fake IP journal entry = %+v", entries)
	}
	if rematched := b.MatchDNS(entries[0].Names, entries[0].Addrs); len(rematched) != 1 || rematched[0].Domain != "192.0.2.1" {
		t.Errorf("fake IP journal rematch = %+v", rematched)
	}
}

func TestFakeIPMaxAddresses(t *testing.T) {
	for limit, want := range map[uint]int{0: 3, 1: 1, 2: 2, 5: 3} {
		a, router := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeRouted, MaxAddresses: limit})
		if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeDomain, "a.test")); err != nil {
			t.Fatal(err)
		}
		// Предел считается для каждого семейства отдельно.
		got := ask(t, a, response(t, "a.test", dns.TypeANY,
			"a.test. 300 IN A 192.0.2.1", "a.test. 300 IN A 192.0.2.2", "a.test. 300 IN A 192.0.2.3",
			"a.test. 300 IN AAAA 2001:db8::1", "a.test. 300 IN AAAA 2001:db8::2", "a.test. 300 IN AAAA 2001:db8::3"))
		routed := router.routes[intID.ID{0, 0, 0, 1}.String()].ips
		if len(got) != 2*want || !slices.Equal(got, routed) || slices.ContainsFunc(got, func(ip string) bool { return !inPool(ip) }) {
			t.Errorf("maxAddresses %d: answer %v, route %v", limit, got, routed)
		}
		if got := ask(t, a, response(t, "b.test", dns.TypeA, "b.test. 300 IN A 192.0.2.1", "b.test. 300 IN A 192.0.2.2")); len(got) != 2 {
			t.Errorf("maxAddresses %d: answer outside the rules was cut: %v", limit, got)
		}
	}
}

func TestFakeIPLeavesSpecialAddresses(t *testing.T) {
	a, _ := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeAll})
	for _, ip := range []string{"0.0.0.0", "127.0.0.1", "192.168.1.10", "198.19.0.5"} {
		if got := ask(t, a, response(t, "x.test", dns.TypeA, "x.test. 300 IN A "+ip)); len(got) != 1 || got[0] != ip {
			t.Errorf("%s became %v", ip, got)
		}
	}
	if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeDomain, "corp.test")); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, a, response(t, "corp.test", dns.TypeA, "corp.test. 300 IN A 10.0.0.5")); !inPool(got[0]) {
		t.Errorf("routed private address was not replaced: %v", got)
	}
	if got := ask(t, a, response(t, "v6.test", dns.TypeAAAA, "v6.test. 300 IN AAAA 2001:db8::1")); len(got) != 1 || !inPool(got[0]) {
		t.Errorf("IPv6: %v", got)
	}
}

func TestFakeIPAnswerDetails(t *testing.T) {
	a, router := fakeIPApp(t, models.AppConfigFakeIP{Enabled: true, Mode: models.FakeIPModeRouted})
	if err := a.AddGroup(fakeIPGroup(1, models.RuleTypeDomain, "a.test")); err != nil {
		t.Fatal(err)
	}

	msg := response(t, "A.Test", dns.TypeA, "A.Test. 300 IN A 192.0.2.1")
	msg.Extra = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: "a.test.", Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.IPv4(192, 0, 2, 1).To4()}}
	reply := a.dnsQueueHook(nil, &msg, "udp", true)
	if reply == nil || reply.Answer[0].Header().Ttl != fakeIPMaxTTL || len(reply.Extra) != 0 || reply.Answer[0].Header().Name != "A.Test." {
		t.Errorf("reply: %v", reply)
	}

	https := "300 IN HTTPS 1 . alpn=h2 ipv4hint=192.0.2.1 ipv6hint=2001:db8::1"
	msg = response(t, "a.test", dns.TypeHTTPS, "a.test. "+https)
	if reply := a.dnsQueueHook(nil, &msg, "udp", true); reply == nil || strings.Contains(reply.String(), "hint") || !strings.Contains(reply.String(), "alpn") {
		t.Errorf("address hints reach the client: %v", reply)
	}
	msg = response(t, "b.test", dns.TypeHTTPS, "b.test. "+https)
	if reply := a.dnsQueueHook(nil, &msg, "udp", true); reply != nil {
		t.Errorf("record outside the rules was changed: %v", reply)
	}

	// TCP-ответ в очереди изменить нельзя: маршрутизируется настоящий адрес.
	msg = response(t, "a.test", dns.TypeA, "a.test. 300 IN A 192.0.2.7")
	if reply := a.dnsQueueHook(nil, &msg, "tcp", false); reply != nil || !router.has(1, "192.0.2.7") {
		t.Errorf("tcp: reply %v, route %v", reply, router.routes)
	}
}

func TestValidateFakeIP(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg models.AppConfigFakeIP
		ok  bool
	}{
		"default":       {constant.DefaultAppConfig.DNSProxy.FakeIP, true},
		"several":       {models.AppConfigFakeIP{Enabled: true, Mode: "all", Pool: []string{"10.1.0.0/16", "10.2.0.0/16"}}, true},
		"unknown mode":  {models.AppConfigFakeIP{Mode: "some"}, false},
		"not a subnet":  {models.AppConfigFakeIP{Pool: []string{"10.1.0.0"}}, false},
		"overlap":       {models.AppConfigFakeIP{Pool: []string{"10.1.0.0/16", "10.1.2.0/24"}}, false},
		"everything":    {models.AppConfigFakeIP{Pool: []string{"0.0.0.0/0"}}, false},
		"enabled empty": {models.AppConfigFakeIP{Enabled: true}, false},
	} {
		if err := validateFakeIP(tc.cfg); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
