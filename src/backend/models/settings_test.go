package models

import "testing"

func TestValidateInterfacePriorities(t *testing.T) {
	for _, names := range [][]string{nil, {}, {"wg0", "nwg0"}, {"missing0"}} {
		if err := ValidateInterfacePriorities(names); err != nil {
			t.Fatal(err)
		}
	}
	for _, names := range [][]string{{"wg0", "wg0"}, {"blackhole"}, {""}, {"wg0+"}, {"bad name"}, {"abcdefghijklmnop"}, {"../wg0"}} {
		if err := ValidateInterfacePriorities(names); err == nil {
			t.Fatalf("accepted %q", names)
		}
	}
}
