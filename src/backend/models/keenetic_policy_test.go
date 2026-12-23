package models

import (
	"strings"
	"testing"
)

func TestValidateKeeneticPolicy(t *testing.T) {
	valid := []AppConfigKeeneticPolicy{
		{},
		{Enabled: false, PolicyID: "", Mode: KeeneticPolicyModeInclude},
		{Enabled: false, PolicyID: "Policy0", Mode: KeeneticPolicyModeExclude},
		{Enabled: true, PolicyID: "Policy0", Mode: KeeneticPolicyModeInclude},
		{Enabled: true, PolicyID: "Policy0", Mode: KeeneticPolicyModeExclude},
		{Enabled: true, PolicyID: "Policy0", Mode: ""},
	}
	for _, cfg := range valid {
		if err := ValidateKeeneticPolicy(cfg); err != nil {
			t.Errorf("ValidateKeeneticPolicy(%+v) = %v, want nil", cfg, err)
		}
	}

	invalid := []AppConfigKeeneticPolicy{
		{Enabled: true, PolicyID: "", Mode: KeeneticPolicyModeInclude},
		{Enabled: true, PolicyID: "Policy0", Mode: "unknown"},
		{Enabled: false, PolicyID: "bad\nid", Mode: KeeneticPolicyModeInclude},
		{Enabled: true, PolicyID: strings.Repeat("a", KeeneticPolicyMaxIDLen+1), Mode: KeeneticPolicyModeInclude},
	}
	for _, cfg := range invalid {
		if err := ValidateKeeneticPolicy(cfg); err == nil {
			t.Errorf("ValidateKeeneticPolicy(%+v) = nil, want error", cfg)
		}
	}
}
