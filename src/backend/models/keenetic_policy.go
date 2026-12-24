package models

import (
	"errors"
	"fmt"
)

const (
	KeeneticPolicyMaxIDLen = 64

	KeeneticPolicyStateDisabled    = "disabled"
	KeeneticPolicyStateReady       = "ready"
	KeeneticPolicyStateUnavailable = "unavailable"
	KeeneticPolicyStateError       = "error"

	KeeneticPolicyReasonNotFound      = "POLICY_NOT_FOUND"
	KeeneticPolicyReasonUnavailable   = "POLICY_UNAVAILABLE"
	KeeneticPolicyReasonRCI           = "RCI_UNAVAILABLE"
	KeeneticPolicyReasonNetfilterFail = "NETFILTER_APPLY_FAILED"
)

// KeeneticPolicy describes one routing policy returned by Keenetic RCI (/rci/show/ip/policy).
type KeeneticPolicy struct {
	ID        string
	Name      string
	Mark      uint32
	Available bool
}

type KeeneticPolicyRuntime struct {
	State  string
	Reason string
}

type KeeneticPolicyStatus struct {
	Settings AppConfigKeeneticPolicy
	Runtime  KeeneticPolicyRuntime
}

// NormalizeKeeneticPolicy fills empty mode with the default ("include").
func NormalizeKeeneticPolicy(c AppConfigKeeneticPolicy) AppConfigKeeneticPolicy {
	if c.Mode == "" {
		c.Mode = KeeneticPolicyModeInclude
	}
	return c
}

// ValidateKeeneticPolicy validates app.keeneticPolicy settings.
func ValidateKeeneticPolicy(c AppConfigKeeneticPolicy) error {
	switch c.Mode {
	case "", KeeneticPolicyModeInclude, KeeneticPolicyModeExclude:
	default:
		return fmt.Errorf("app.keeneticPolicy.mode %q is unknown, use %q or %q",
			c.Mode, KeeneticPolicyModeInclude, KeeneticPolicyModeExclude)
	}
	if err := ValidateKeeneticPolicyID(c.PolicyID, c.Enabled); err != nil {
		return fmt.Errorf("app.keeneticPolicy.policyId: %w", err)
	}
	return nil
}

// ValidateKeeneticPolicyID checks length and rejects control characters.
func ValidateKeeneticPolicyID(id string, required bool) error {
	if id == "" {
		if required {
			return errors.New("must not be empty when enabled")
		}
		return nil
	}
	if len(id) > KeeneticPolicyMaxIDLen {
		return fmt.Errorf("longer than %d bytes", KeeneticPolicyMaxIDLen)
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] == 0x7f {
			return errors.New("contains control characters")
		}
	}
	return nil
}
