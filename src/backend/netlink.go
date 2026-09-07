package magitrickle

import (
	"fmt"
	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
)

func subscribeLinkUpdates() (chan netlink.LinkUpdate, chan struct{}, error) {
	updates, done := make(chan netlink.LinkUpdate), make(chan struct{})
	if err := netlink.LinkSubscribe(updates, done); err != nil {
		return nil, nil, fmt.Errorf("subscribe links: %w", err)
	}
	return updates, done, nil
}
func subscribeAddrUpdates() (chan netlink.AddrUpdate, chan struct{}, error) {
	updates, done := make(chan netlink.AddrUpdate), make(chan struct{})
	if err := netlink.AddrSubscribe(updates, done); err != nil {
		return nil, nil, fmt.Errorf("subscribe addresses: %w", err)
	}
	return updates, done, nil
}
func (a *App) handleLink(event netlink.LinkUpdate) {
	for _, group := range a.ruleSetSnapshot() {
		if err := group.LinkUpHook(event); err != nil {
			log.Error().Err(err).Msg("failed to refresh interface routes")
		}
	}
}
func (a *App) handleAddr(event netlink.AddrUpdate) {
	for _, group := range a.ruleSetSnapshot() {
		if err := group.AddrChangeHook(event); err != nil {
			log.Error().Err(err).Msg("failed to refresh address routes")
		}
	}
}
