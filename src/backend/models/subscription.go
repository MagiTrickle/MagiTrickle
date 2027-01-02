package models

import (
	"slices"

	"magitrickle/utils/intID"
)

type SubscriptionOverride struct {
	Rule   string `yaml:"rule"`
	Type   string `yaml:"type,omitempty"`
	Enable *bool  `yaml:"enable,omitempty"`
}

func (o SubscriptionOverride) Equal(other SubscriptionOverride) bool {
	if o.Rule != other.Rule || o.Type != other.Type {
		return false
	}
	if (o.Enable == nil) != (other.Enable == nil) {
		return false
	}
	return o.Enable == nil || *o.Enable == *other.Enable
}

type SubscriptionRule struct {
	ID     intID.ID `yaml:"id"`
	Rule   string   `yaml:"rule"`
	Type   string   `yaml:"type"`
	Enable bool     `yaml:"enable"`
}

type Subscription struct {
	ID        intID.ID `yaml:"id"`
	Name      string   `yaml:"name"`
	Interface string   `yaml:"interface"`
	// FetchInterface — интерфейс, через который скачивается список; пусто — по обычным маршрутам.
	FetchInterface string                 `yaml:"fetch_interface,omitempty"`
	Enable         bool                   `yaml:"enable"`
	Priority       int                    `yaml:"priority"`
	URL            string                 `yaml:"url"`
	Interval       uint32                 `yaml:"interval"`
	LastUpdate     uint32                 `yaml:"-"`
	LastCheck      uint32                 `yaml:"-"`
	BodyHash       [32]byte               `yaml:"-"`
	Overrides      []SubscriptionOverride `yaml:"overrides,omitempty"`
	Rules          []*SubscriptionRule    `yaml:"-"`
}

// CheckedAt возвращает время последней успешной проверки подписки: LastCheck,
// а если после запуска проверки ещё не было — сохранённый в конфиге LastUpdate.
func (s *Subscription) CheckedAt() uint32 {
	if s.LastCheck != 0 {
		return s.LastCheck
	}
	return s.LastUpdate
}

// Clone возвращает копию подписки с собственным срезом правил. Сами правила
// общие, поэтому менять их на месте нельзя — только заменять в срезе.
func (s *Subscription) Clone() *Subscription {
	clone := *s
	clone.Overrides = slices.Clone(s.Overrides)
	clone.Rules = slices.Clone(s.Rules)
	return &clone
}

// WithID возвращает копию правила с другим ID.
func (r *SubscriptionRule) WithID(id intID.ID) *SubscriptionRule {
	copied := *r
	copied.ID = id
	return &copied
}
