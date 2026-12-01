package magitrickle

import (
	"strings"
	"testing"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/recordsCache"

	"github.com/miekg/dns"
)

func queueApp(t *testing.T, edit func(*models.AppConfig)) *App {
	t.Helper()
	cfg := constant.DefaultAppConfig
	if edit != nil {
		edit(&cfg)
	}
	a := &App{recordsCache: recordsCache.New()}
	a.config.Store(&cfg)
	return a
}

func TestDNSQueueHookDropsAAAA(t *testing.T) {
	a := queueApp(t, nil)
	msg := aaaaResponse()

	reply := a.dnsQueueHook(nil, &msg, "udp", true)
	if reply == nil || len(reply.Answer) != 1 || reply.Answer[0].Header().Rrtype != dns.TypeA {
		t.Fatalf("client must get only the A record, got %v", reply)
	}
	if len(msg.Answer) != 2 {
		t.Error("the intercepted message itself was modified")
	}
	if got := a.recordsCache.GetAddresses("v4.example"); len(got) != 1 {
		t.Errorf("A record not processed: %v", got)
	}
	if got := a.recordsCache.GetAddresses("v6.example"); len(got) != 0 {
		t.Errorf("dropped AAAA record was processed: %v", got)
	}
}

func TestDNSQueueHookLeavesUnchangedResponses(t *testing.T) {
	a := queueApp(t, nil)
	msg := aaaaResponse()
	msg.Answer = msg.Answer[:1] // A only: nothing to drop

	if reply := a.dnsQueueHook(nil, &msg, "udp", true); reply != nil {
		t.Errorf("unchanged response must pass as is, got %v", reply)
	}
	if got := a.recordsCache.GetAddresses("v4.example"); len(got) != 1 {
		t.Errorf("A record not processed: %v", got)
	}
}

func TestDNSQueueHookRoutesWhatTheClientGets(t *testing.T) {
	for name, tc := range map[string]struct {
		edit      func(*models.AppConfig)
		canModify bool
	}{
		"tcp cannot be modified": {nil, false},
		"drop disabled":          {func(c *models.AppConfig) { c.DNSProxy.DisableDropAAAA = true }, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := queueApp(t, tc.edit)
			msg := aaaaResponse()
			if reply := a.dnsQueueHook(nil, &msg, "tcp", tc.canModify); reply != nil {
				t.Fatalf("response must pass as is, got %v", reply)
			}
			if got := a.recordsCache.GetAddresses("v6.example"); len(got) != 1 {
				t.Errorf("AAAA the client receives was not processed: %v", got)
			}
		})
	}
}

func ptrResponse() dns.Msg {
	var m dns.Msg
	m.SetQuestion("1.1.168.192.in-addr.arpa.", dns.TypePTR)
	m.Response = true
	m.Answer = []dns.RR{&dns.PTR{
		Hdr: dns.RR_Header{Name: "1.1.168.192.in-addr.arpa.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 60},
		Ptr: "router.lan.",
	}}
	return m
}

func TestDNSQueueHookFakePTR(t *testing.T) {
	msg := ptrResponse()
	reply := queueApp(t, nil).dnsQueueHook(nil, &msg, "udp", true)
	if reply == nil || reply.Rcode != dns.RcodeNameError || reply.Id != msg.Id || len(reply.Answer) != 0 {
		t.Fatalf("PTR must be answered with NXDOMAIN, got %v", reply)
	}

	msg = ptrResponse()
	disabled := queueApp(t, func(c *models.AppConfig) { c.DNSProxy.DisableFakePTR = true })
	if reply := disabled.dnsQueueHook(nil, &msg, "udp", true); reply != nil {
		t.Errorf("PTR with disableFakePTR must pass as is, got %v", reply)
	}
}

func TestValidateDNSMode(t *testing.T) {
	for _, mode := range []string{models.DNSModeAuto, models.DNSModeNFQueue, models.DNSModeProxy} {
		cfg := constant.DefaultAppConfig
		cfg.DNSProxy.Mode = mode
		if err := validateAppConfig(&cfg); err != nil {
			t.Errorf("mode %q: %v", mode, err)
		}
	}
	cfg := constant.DefaultAppConfig
	cfg.DNSProxy.Mode = "mitm"
	if err := validateAppConfig(&cfg); err == nil || !strings.Contains(err.Error(), "app.dnsProxy.mode") {
		t.Errorf("unknown mode: %v", err)
	}
}
