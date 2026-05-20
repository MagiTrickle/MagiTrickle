package subscriptions

import (
	"fmt"

	"magitrickle/models"
	"magitrickle/rulesets"
)

const runtimeKeyPrefix = "sub-"

func BuildRuntimeRuleSets(subs []*models.Subscription) []rulesets.Spec {
	groups := make([]rulesets.Spec, 0, len(subs))
	for _, sub := range subs {
		if sub == nil {
			continue
		}

		groups = append(groups, subscriptionAsRuntimeRuleSet(sub))
	}
	return groups
}

func subscriptionAsRuntimeRuleSet(sub *models.Subscription) rulesets.Spec {
	enable := sub.Enable
	if sub.Interface == "" {
		enable = false
	}

	name := sub.Name
	if name == "" {
		name = fmt.Sprintf("subscription:%s", sub.ID.String())
	}

	return rulesets.Spec{
		Subscription: sub,
		ID:           sub.ID,
		RuntimeKey:   runtimeKeyPrefix + sub.ID.String(),
		Name:         name,
		Interface:    sub.Interface,
		Enable:       enable,
	}
}
