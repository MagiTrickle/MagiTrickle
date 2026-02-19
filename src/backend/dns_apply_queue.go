package magitrickle

import (
	"magitrickle/internal/dnsapply"
	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
)

func (a *App) enqueueIPv4Subnet(group *Group, subnet netfilterTools.IPv4Subnet, ttl uint32) {
	if ttl == 0 {
		return
	}

	task := dnsapply.Task{
		Key: group.ID.String() + "|4|" + subnet.String(),
		TTL: ttl,
		Apply: func(taskTTL uint32) error {
			err := group.AddIPv4Subnet(subnet, netfilterTools.NewIPSetTimeout(taskTTL))
			if err != nil {
				log.Error().
					Err(err).
					Str("groupId", group.ID.String()).
					Str("subnet", subnet.String()).
					Uint32("ttl", taskTTL).
					Msg("failed to apply IPv4 subnet from queue")
			}
			return err
		},
	}

	if a.dnsApplyQueue == nil {
		_ = task.Apply(task.TTL)
		return
	}
	_ = a.dnsApplyQueue.Enqueue(task)
}

func (a *App) enqueueIPv6Subnet(group *Group, subnet netfilterTools.IPv6Subnet, ttl uint32) {
	if ttl == 0 {
		return
	}

	task := dnsapply.Task{
		Key: group.ID.String() + "|6|" + subnet.String(),
		TTL: ttl,
		Apply: func(taskTTL uint32) error {
			err := group.AddIPv6Subnet(subnet, netfilterTools.NewIPSetTimeout(taskTTL))
			if err != nil {
				log.Error().
					Err(err).
					Str("groupId", group.ID.String()).
					Str("subnet", subnet.String()).
					Uint32("ttl", taskTTL).
					Msg("failed to apply IPv6 subnet from queue")
			}
			return err
		},
	}

	if a.dnsApplyQueue == nil {
		_ = task.Apply(task.TTL)
		return
	}
	_ = a.dnsApplyQueue.Enqueue(task)
}
