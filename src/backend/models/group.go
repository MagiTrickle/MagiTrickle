package models

import (
	"magitrickle/utils/intID"
)

type Group struct {
	ID        intID.ID `yaml:"id"`
	Name      string   `yaml:"name"`
	Color     string   `yaml:"color"`
	Interface string   `yaml:"interface"`
	Enable    bool     `yaml:"enable"`
	Rules     []*Rule  `yaml:"rules"`
}

func (g *Group) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type groupYAML struct {
		ID        intID.ID `yaml:"id"`
		Name      string   `yaml:"name"`
		Color     string   `yaml:"color"`
		Interface string   `yaml:"interface"`
		Enable    *bool    `yaml:"enable"`
		Rules     []*Rule  `yaml:"rules"`
	}

	var raw groupYAML
	if err := unmarshal(&raw); err != nil {
		return err
	}

	g.ID = raw.ID
	g.Name = raw.Name
	g.Color = raw.Color
	g.Interface = raw.Interface
	g.Enable = true
	if raw.Enable != nil {
		g.Enable = *raw.Enable
	}
	g.Rules = raw.Rules
	return nil
}
