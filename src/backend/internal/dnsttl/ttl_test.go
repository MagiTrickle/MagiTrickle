package dnsttl

import (
	"math"
	"testing"
	"time"
)

func TestNormalizeFromDurationCeilAndMinOneSecond(t *testing.T) {
	ttl, ok := NormalizeFromDuration(100*time.Millisecond, 0)
	if !ok {
		t.Fatalf("expected ttl to be valid")
	}
	if ttl != 1 {
		t.Fatalf("expected ttl=1, got %d", ttl)
	}
}

func TestNormalizeFromRecordSaturatesAndClamps(t *testing.T) {
	ttl := NormalizeFromRecord(math.MaxUint32, 100, 3600)
	if ttl != 3600 {
		t.Fatalf("expected ttl=3600, got %d", ttl)
	}
}
