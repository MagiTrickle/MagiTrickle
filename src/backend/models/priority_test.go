package models

import (
	"testing"

	"go.yaml.in/yaml/v2"
)

func TestValidatePriority(t *testing.T) {
	for _, p := range []int{MinPriority, DefaultSubscriptionPriority, DefaultGroupPriority, MaxPriority} {
		if err := ValidatePriority(p); err != nil {
			t.Errorf("ValidatePriority(%d) = %v, want nil", p, err)
		}
	}
	for _, p := range []int{-1, MinPriority - 1, MaxPriority + 1, 70000} {
		if err := ValidatePriority(p); err == nil {
			t.Errorf("ValidatePriority(%d) = nil, want error", p)
		}
	}
}

func TestConfigYAMLUnmarshalsOutOfRangePriorities(t *testing.T) {
	raw := `configVersion: 0.9.0
groups:
  - id: "00000001"
    priority: -1
  - id: "00000002"
    priority: 70000
subscriptions:
  - id: "00000003"
    priority: -5
  - id: "00000004"
    priority: 70000
`
	var cfg RulesConfig
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("yaml.Unmarshal failed: %v", err)
	}
	if cfg.Groups == nil || len(*cfg.Groups) != 2 || (*cfg.Groups)[0].Priority != -1 || (*cfg.Groups)[1].Priority != 70000 {
		t.Fatalf("unexpected groups: %+v", cfg.Groups)
	}
	if cfg.Subscriptions == nil || len(*cfg.Subscriptions) != 2 || (*cfg.Subscriptions)[0].Priority != -5 || (*cfg.Subscriptions)[1].Priority != 70000 {
		t.Fatalf("unexpected subscriptions: %+v", cfg.Subscriptions)
	}
}
