package models

import (
	"sync"

	"magitrickle/utils/intID"
)

type SubscriptionRule struct {
	ID     intID.ID `yaml:"id"`
	Rule   string   `yaml:"rule"`
	Type   string   `yaml:"type"`
	Enable bool     `yaml:"enable"`

	compileOnce sync.Once
	compileWait sync.WaitGroup
	compileErr  error
	compiled    func(string) bool
}

type Subscription struct {
	ID         intID.ID            `yaml:"id"`
	Name       string              `yaml:"name"`
	Interface  string              `yaml:"interface"`
	Enable     bool                `yaml:"enable"`
	URL        string              `yaml:"url"`
	Interval   uint32              `yaml:"interval"`
	LastUpdate uint32              `yaml:"last_update"`
	LastCheck  uint32              `yaml:"-"`
	Rules      []*SubscriptionRule `yaml:"rules"`
}

func (s *Subscription) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type subscriptionYAML struct {
		ID         intID.ID            `yaml:"id"`
		Name       string              `yaml:"name"`
		Interface  string              `yaml:"interface"`
		Enable     *bool               `yaml:"enable"`
		URL        string              `yaml:"url"`
		Interval   uint32              `yaml:"interval"`
		LastUpdate uint32              `yaml:"last_update"`
		Rules      []*SubscriptionRule `yaml:"rules"`
	}

	var raw subscriptionYAML
	if err := unmarshal(&raw); err != nil {
		return err
	}

	s.ID = raw.ID
	s.Name = raw.Name
	s.Interface = raw.Interface
	s.Enable = true
	if raw.Enable != nil {
		s.Enable = *raw.Enable
	}
	s.URL = raw.URL
	s.Interval = raw.Interval
	s.LastUpdate = raw.LastUpdate
	s.LastCheck = 0
	s.Rules = raw.Rules
	return nil
}
