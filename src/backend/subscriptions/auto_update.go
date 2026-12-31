package subscriptions

import (
	"time"

	"magitrickle/models"
)

func IsDue(sub *models.Subscription, now time.Time) bool {
	if sub == nil || !sub.Enable || sub.URL == "" {
		return false
	}
	if sub.Interval == 0 {
		return len(sub.Rules) == 0 && sub.CheckedAt() == 0
	}
	lastCheck := sub.CheckedAt()
	if lastCheck > 0 && uint64(now.Unix()) < uint64(lastCheck)+uint64(sub.Interval) {
		return false
	}
	return true
}
