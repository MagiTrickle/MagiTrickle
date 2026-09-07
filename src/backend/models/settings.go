package models

import (
	"fmt"
	"strings"
)

type Settings struct {
	InterfacePriorities []string `json:"interfacePriorities"`
}

func ValidateInterfacePriorities(names []string) error {
	if len(names) > 64 {
		return fmt.Errorf("at most 64 interfaces are allowed")
	}
	seen := make(map[string]bool)
	for _, name := range names {
		if name == "" || name == "blackhole" || len(name) > 15 || strings.ContainsAny(name, " /:\t\r\n\x00+\\") || name == "." || name == ".." {
			return fmt.Errorf("invalid interface name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate interface %q", name)
		}
		seen[name] = true
	}
	return nil
}
