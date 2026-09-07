package netfilterTools

import "slices"

func (nh *Helper) SetInterfacePriorities(names []string) {
	nh.interfacePriorities.Store(slices.Clone(names))
}

// A group starts at its selected interface, and only uses lower-priority entries.
// An unlisted interface retains the original direct-to-blackhole behavior.
func (nh *Helper) routeCandidates(primary string) []string {
	if primary == Blackhole {
		return nil
	}
	if value := nh.interfacePriorities.Load(); value != nil {
		names := value.([]string)
		if index := slices.Index(names, primary); index >= 0 {
			return names[index:]
		}
	}
	return []string{primary}
}
