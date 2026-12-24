package models

import "fmt"

// Приоритет группы или подписки (Group.Priority, Subscription.Priority): если
// адрес подпадает под несколько из них, действует та, у которой число больше.
const (
	MinPriority = 1
	MaxPriority = 999

	// DefaultGroupPriority и DefaultSubscriptionPriority действуют, пока
	// приоритет не задан.
	DefaultGroupPriority        = 300
	DefaultSubscriptionPriority = 100
)

// ValidatePriority проверяет, что приоритет в допустимых границах.
func ValidatePriority(priority uint16) error {
	if priority < MinPriority || priority > MaxPriority {
		return fmt.Errorf("priority %d must be between %d and %d", priority, MinPriority, MaxPriority)
	}
	return nil
}
