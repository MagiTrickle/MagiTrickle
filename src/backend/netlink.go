package magitrickle

import (
	"fmt"
	"net"
	"slices"

	"magitrickle/constant"
	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func subscribeLinkUpdates() (chan netlink.LinkUpdate, chan struct{}, error) {
	linkUpdateChannel := make(chan netlink.LinkUpdate)
	done := make(chan struct{})
	if err := netlink.LinkSubscribe(linkUpdateChannel, done); err != nil {
		return nil, nil, fmt.Errorf("failed to subscribe to link updates: %w", err)
	}
	return linkUpdateChannel, done, nil
}

func subscribeRouteUpdates() (chan netlink.RouteUpdate, chan struct{}, error) {
	routeUpdateChannel := make(chan netlink.RouteUpdate)
	done := make(chan struct{})
	if err := netlink.RouteSubscribe(routeUpdateChannel, done); err != nil {
		return nil, nil, fmt.Errorf("failed to subscribe to route updates: %w", err)
	}
	return routeUpdateChannel, done, nil
}

// handleLink обрабатывает события изменения состояния сетевых интерфейсов
func (a *App) handleLink(event netlink.LinkUpdate) {
	switch event.Header.Type {
	case unix.RTM_NEWLINK:
		linkAttrs := event.Link.Attrs()
		if linkAttrs.Flags&net.FlagUp == 0 {
			break
		}

		ifaceName := linkAttrs.Name
		if !slices.Contains(constant.IgnoredInterfaces, ifaceName) {
			log.Debug().
				Str("interface", ifaceName).
				Int("type", int(event.Header.Type)).
				Msg("interface up")
		}
		for _, group := range a.ruleSetSnapshot() {
			if routeIface := group.RouteInterface(); routeIface != netfilterTools.Direct && routeIface != ifaceName {
				continue
			}

			if err := group.LinkUpHook(event); err != nil {
				log.Error().
					Err(err).
					Str("group", group.IDValue().String()).
					Msg("error while handling interface up")
			}
		}

	case unix.RTM_DELLINK:
		log.Debug().
			Str("interface", event.Link.Attrs().Name).
			Int("type", int(event.Header.Type)).
			Msg("interface del")
	}
}

func (a *App) handleRoute(event netlink.RouteUpdate) {
	if event.Route.Table != unix.RT_TABLE_MAIN || !isDefaultRouteUpdate(event.Route) {
		return
	}

	log.Debug().
		Int("type", int(event.Type)).
		Int("table", event.Route.Table).
		Str("route", event.Route.String()).
		Msg("default route update")

	for _, group := range a.ruleSetSnapshot() {
		if group.RouteInterface() != netfilterTools.Direct {
			continue
		}

		if err := group.RouteUpdateHook(); err != nil {
			log.Error().
				Err(err).
				Str("group", group.IDValue().String()).
				Msg("error while handling route update")
		}
	}
}

func isDefaultRouteUpdate(route netlink.Route) bool {
	if route.Dst == nil {
		return true
	}

	ones, bits := route.Dst.Mask.Size()
	return bits > 0 && ones == 0
}
