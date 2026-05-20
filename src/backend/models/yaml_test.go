package models

import (
	"testing"

	"go.yaml.in/yaml/v2"
)

func TestGroupUnmarshalYAMLDefaultsEnableToTrue(t *testing.T) {
	var group Group
	if err := yaml.Unmarshal([]byte("name: Example\n"), &group); err != nil {
		t.Fatalf("unmarshal group: %v", err)
	}
	if !group.Enable {
		t.Fatal("expected missing group enable to default to true")
	}
}

func TestGroupUnmarshalYAMLKeepsExplicitFalseEnable(t *testing.T) {
	var group Group
	if err := yaml.Unmarshal([]byte("name: Example\nenable: false\n"), &group); err != nil {
		t.Fatalf("unmarshal group: %v", err)
	}
	if group.Enable {
		t.Fatal("expected explicit group enable=false to be preserved")
	}
}

func TestSubscriptionUnmarshalYAMLDefaultsEnableToTrue(t *testing.T) {
	var sub Subscription
	if err := yaml.Unmarshal([]byte("name: Example\n"), &sub); err != nil {
		t.Fatalf("unmarshal subscription: %v", err)
	}
	if !sub.Enable {
		t.Fatal("expected missing subscription enable to default to true")
	}
}

func TestSubscriptionUnmarshalYAMLKeepsExplicitFalseEnable(t *testing.T) {
	var sub Subscription
	if err := yaml.Unmarshal([]byte("name: Example\nenable: false\n"), &sub); err != nil {
		t.Fatalf("unmarshal subscription: %v", err)
	}
	if sub.Enable {
		t.Fatal("expected explicit subscription enable=false to be preserved")
	}
}
