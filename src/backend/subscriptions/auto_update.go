package subscriptions

import (
	"strings"
	"time"

	"magitrickle/models"
)

func IsDue(sub *models.Subscription, now time.Time) bool {
	if sub == nil || !sub.Enable || sub.URL == "" || sub.Interval == 0 {
		return false
	}
	lastCheck := sub.CheckedAt()
	if lastCheck > 0 && uint64(now.Unix()) < uint64(lastCheck)+uint64(sub.Interval) {
		return false
	}
	return true
}

func PlanRefresh(currentRules []*models.SubscriptionRule, list string) (refreshed []*models.SubscriptionRule, changed bool) {
	refreshed, changed, _ = parseAndRefresh(strings.NewReader(list), currentRules, nil)
	return refreshed, changed
}
