package magitrickle

import "testing"

func TestGetInterfaceAddressesMissingInterfaceIsNonFatal(t *testing.T) {
	a := New()

	a.locker.Lock()
	a.config.Link = []string{"__magitrickle_nonexistent_link__"}
	a.locker.Unlock()

	addrs, err := a.getInterfaceAddresses()
	if err != nil {
		t.Fatalf("expected missing interface to be non-fatal, got error: %v", err)
	}
	if len(addrs) != 0 {
		t.Fatalf("expected no addresses for missing interface, got: %d", len(addrs))
	}
}
