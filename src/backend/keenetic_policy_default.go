//go:build !entware_kn

package magitrickle

import (
	"context"

	"magitrickle/utils/netfilterTools"
)

type keeneticPolicyState struct{}

func (a *App) setRouter(rt *netfilterTools.Router)        { a.router = rt }
func (a *App) setDNSQueue(q *netfilterTools.DNSQueue)      { a.dnsQueue = q }
func (a *App) setDNSOverrider(pr *netfilterTools.PortRemap) { a.dnsOverrider = pr }
func (a *App) currentPolicyScope() netfilterTools.PolicyScope    { return netfilterTools.PolicyScope{} }
func (a *App) initKeeneticPolicyForStart(func())                 {}
func (a *App) syncKeeneticPolicy(context.Context, bool)          {}
func (a *App) requestKeeneticPolicySync()                        {}
func (a *App) refreshPolicyLocalAddrs() {
	if a.router != nil {
		_ = a.router.RefreshPolicy()
	}
}
