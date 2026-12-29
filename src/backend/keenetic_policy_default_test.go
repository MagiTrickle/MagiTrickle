//go:build !entware_kn

package magitrickle

import (
	"context"
	"testing"

	"magitrickle/utils/netfilterTools"
)

func TestKeeneticPolicyDefaultNoOps(t *testing.T) {
	a := &App{}
	rt := &netfilterTools.Router{}
	q := &netfilterTools.DNSQueue{}
	pr := &netfilterTools.PortRemap{}

	a.setRouter(rt)
	a.setDNSQueue(q)
	a.setDNSOverrider(pr)
	if a.router != rt || a.dnsQueue != q || a.dnsOverrider != pr {
		t.Fatal("default setters did not assign fields")
	}
	a.initKeeneticPolicyForStart(func() {})
	if scope := a.currentPolicyScope(); scope.Mode != netfilterTools.PolicyTrafficOff {
		t.Fatalf("currentPolicyScope = %+v, want off", scope)
	}
	a.requestKeeneticPolicySync()
	a.syncKeeneticPolicy(context.Background(), true)
	a.refreshPolicyLocalAddrs()
}
