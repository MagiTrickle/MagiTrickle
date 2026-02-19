package dnsttl

import (
	"math"
	"time"
)

func saturatingAddUint32(a, b uint32) uint32 {
	if a > math.MaxUint32-b {
		return math.MaxUint32
	}
	return a + b
}

func NormalizeFromRecord(ttl uint32, additionalTTL uint32, maxTTL uint32) uint32 {
	ttl = saturatingAddUint32(ttl, additionalTTL)
	if ttl == 0 {
		ttl = 1
	}

	if maxTTL > 0 && ttl > maxTTL {
		return maxTTL
	}
	return ttl
}

func NormalizeFromDuration(d time.Duration, maxTTL uint32) (uint32, bool) {
	if d <= 0 {
		return 0, false
	}

	sec := uint64((d + time.Second - 1) / time.Second)
	if sec == 0 {
		sec = 1
	}

	if sec > math.MaxUint32 {
		sec = math.MaxUint32
	}
	ttl := uint32(sec)

	if maxTTL > 0 && ttl > maxTTL {
		ttl = maxTTL
	}

	if ttl == 0 {
		return 0, false
	}
	return ttl, true
}
