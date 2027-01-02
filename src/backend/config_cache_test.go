package magitrickle

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

func TestSubscriptionCacheRoundTrip(t *testing.T) {
	cases := []struct {
		name       string
		lastUpdate uint32
		bodyHash   [32]byte
		rules      []*models.SubscriptionRule
	}{
		{
			name:       "empty",
			lastUpdate: 1700000000,
			bodyHash:   [32]byte{0xe3, 0xb0, 0xc4, 0x42},
			rules:      nil,
		},
		{
			name:       "all rule types, custom type, nil entries, special chars",
			lastUpdate: 1767200001,
			bodyHash:   [32]byte{0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x03, 0x04},
			rules: []*models.SubscriptionRule{
				{ID: intID.ID{1, 2, 3, 4}, Type: "", Rule: "empty-type.example", Enable: true},
				nil,
				{ID: intID.ID{2, 3, 4, 5}, Type: models.RuleTypeNamespace, Rule: "ns.example.com", Enable: true},
				{ID: intID.ID{3, 4, 5, 6}, Type: models.RuleTypeDomain, Rule: "exact.example.com", Enable: false},
				{ID: intID.ID{4, 5, 6, 7}, Type: models.RuleTypeWildcard, Rule: "*.wild.example", Enable: true},
				{ID: intID.ID{5, 6, 7, 8}, Type: models.RuleTypeRegEx, Rule: "tab\tquote\"newline\n\\slash\x00nul", Enable: false},
				{ID: intID.ID{6, 7, 8, 9}, Type: models.RuleTypeSubnet, Rule: "192.0.2.0/24", Enable: true},
				{ID: intID.ID{7, 8, 9, 10}, Type: models.RuleTypeSubnet6, Rule: "2001:db8::/32", Enable: true},
				{ID: intID.ID{8, 9, 10, 11}, Type: models.RuleTypeDSCP, Rule: "ef", Enable: false},
				{ID: intID.ID{9, 10, 11, 12}, Type: "custom-type", Rule: "custom.example", Enable: true},
				{ID: intID.ID{10, 11, 12, 13}, Type: "another\tcustom", Rule: "", Enable: false},
				nil,
			},
		},
	}

	// Verify chunk boundaries around subCacheChunkRules (512).
	for _, n := range []int{subCacheChunkRules - 1, subCacheChunkRules, subCacheChunkRules + 1, subCacheChunkRules*2 + 7} {
		rules := make([]*models.SubscriptionRule, n)
		for i := 0; i < n; i++ {
			var id intID.ID
			binary.LittleEndian.PutUint32(id[:], uint32(i+1))
			typ := models.RuleTypeNamespace
			if i%17 == 0 {
				typ = models.RuleTypeSubnet
			} else if i%97 == 0 {
				typ = "custom-chunk-type"
			}
			rules[i] = &models.SubscriptionRule{
				ID:     id,
				Type:   typ,
				Rule:   fmt.Sprintf("node-%d.example.com", i),
				Enable: i%3 != 0,
			}
		}
		cases = append(cases, struct {
			name       string
			lastUpdate uint32
			bodyHash   [32]byte
			rules      []*models.SubscriptionRule
		}{
			name:       fmt.Sprintf("chunk_boundary_%d", n),
			lastUpdate: uint32(1700000000 + n),
			bodyHash:   [32]byte{byte(n), byte(n >> 8)},
			rules:      rules,
		})
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sub := &models.Subscription{LastUpdate: tc.lastUpdate, BodyHash: tc.bodyHash, Rules: tc.rules}
			var buf bytes.Buffer
			if err := writeSubscriptionCache(&buf, sub); err != nil {
				t.Fatalf("writeSubscriptionCache: %v", err)
			}

			path := filepath.Join(dir, tc.name+subCacheExt)
			if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}

			gotTS, gotBodyHash, gotRules, gotHash, err := readSubscriptionCache(path)
			if err != nil {
				t.Fatalf("readSubscriptionCache: %v", err)
			}
			if gotTS != tc.lastUpdate {
				t.Fatalf("lastUpdate = %d, want %d", gotTS, tc.lastUpdate)
			}
			if gotBodyHash != tc.bodyHash {
				t.Fatalf("bodyHash = %x, want %x", gotBodyHash, tc.bodyHash)
			}

			var wantRules []*models.SubscriptionRule
			for _, r := range tc.rules {
				if r != nil {
					wantRules = append(wantRules, r)
				}
			}
			if len(gotRules) != len(wantRules) {
				t.Fatalf("len(rules) = %d, want %d", len(gotRules), len(wantRules))
			}
			for i, want := range wantRules {
				if *gotRules[i] != *want {
					t.Fatalf("rule[%d] = %+v, want %+v", i, *gotRules[i], *want)
				}
			}

			wantHash, err := hashSubscriptionCache(sub)
			if err != nil {
				t.Fatalf("hashSubscriptionCache: %v", err)
			}
			if gotHash != wantHash {
				t.Fatalf("rawHash = %x, want %x", gotHash, wantHash)
			}
		})
	}
}

func TestSubscriptionCacheRejectsCorruption(t *testing.T) {
	sub := &models.Subscription{
		LastUpdate: 1767200000,
		Rules: []*models.SubscriptionRule{
			{ID: intID.ID{0xaa, 0xbb, 0xcc, 0xdd}, Type: models.RuleTypeNamespace, Rule: "alpha.example.com", Enable: true},
			{ID: intID.ID{0x11, 0x22, 0x33, 0x44}, Type: models.RuleTypeSubnet, Rule: "198.51.100.0/24", Enable: false},
		},
	}
	var validBuf bytes.Buffer
	if err := writeSubscriptionCache(&validBuf, sub); err != nil {
		t.Fatal(err)
	}
	valid := validBuf.Bytes()

	mutate := func(fn func([]byte) []byte) []byte {
		cp := append([]byte(nil), valid...)
		return fn(cp)
	}

	cases := map[string][]byte{
		"empty":            nil,
		"truncated header": valid[:10],
		"bad magic": mutate(func(b []byte) []byte {
			b[0] = 'X'
			return b
		}),
		"bounds exceeded rules": mutate(func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[8:12], maxSubCacheRules+1)
			return b
		}),
		"bounds exceeded bytes": mutate(func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[12:16], maxSubCacheRuleBytes+1)
			return b
		}),
		"flipped bit in body hash": mutate(func(b []byte) []byte {
			b[20] ^= 0x01
			return b
		}),
		"flipped bit in raw ID": mutate(func(b []byte) []byte {
			b[subCacheHeaderSize] ^= 0x01
			return b
		}),
		"corrupted flate payload": mutate(func(b []byte) []byte {
			b[subCacheHeaderSize+len(sub.Rules)*4+2] ^= 0xff
			return b
		}),
		"truncated trailer": valid[:len(valid)-2],
		"corrupted crc32": mutate(func(b []byte) []byte {
			b[len(b)-1] ^= 0x01
			return b
		}),
		"trailing garbage": append(append([]byte(nil), valid...), 0x00),
	}

	dir := t.TempDir()
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, "bad"+subCacheExt)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, _, _, err := readSubscriptionCache(path); err == nil {
				t.Fatalf("readSubscriptionCache(%s) succeeded, want error", name)
			}
		})
	}
}

func TestSubscriptionCacheSpaceCheck(t *testing.T) {
	orig := subCacheFSStats
	t.Cleanup(func() { subCacheFSStats = orig })

	dir := t.TempDir()
	sub := &models.Subscription{
		ID:         intID.ID{0x12, 0x34, 0x56, 0x78},
		LastUpdate: 1767200000,
		Rules: []*models.SubscriptionRule{
			{ID: intID.ID{1}, Type: models.RuleTypeNamespace, Rule: "example.com", Enable: true},
		},
	}
	cachePath := filepath.Join(dir, sub.ID.String()+subCacheExt)

	// Enough room: writes cache normally.
	subCacheFSStats = func(string) (uint64, uint64, error) {
		return 64 * 1024 * 1024, 20 * 1024 * 1024, nil
	}
	written, err := writeSubscriptionCacheFile(dir, cachePath, sub)
	if err != nil || !written {
		t.Fatalf("with enough space: written=%v err=%v, want true, nil", written, err)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected cache file to exist: %v", err)
	}

	// Low space (below 4 MiB reserve on 32 MiB tmpfs): skips write and removes stale cache file.
	subCacheFSStats = func(string) (uint64, uint64, error) {
		return 32 * 1024 * 1024, 2 * 1024 * 1024, nil
	}
	written, err = writeSubscriptionCacheFile(dir, cachePath, sub)
	if err != nil || written {
		t.Fatalf("with low space: written=%v err=%v, want false, nil", written, err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("stale cache file was not removed on low space: err=%v", err)
	}

	// Large disk (500 GiB) with 40 GiB free (8% < 10%) still succeeds because reserve caps at 16 MiB.
	subCacheFSStats = func(string) (uint64, uint64, error) {
		return 500 * 1024 * 1024 * 1024, 40 * 1024 * 1024 * 1024, nil
	}
	written, err = writeSubscriptionCacheFile(dir, cachePath, sub)
	if err != nil || !written {
		t.Fatalf("on large disk with 40 GiB free: written=%v err=%v, want true, nil", written, err)
	}

	// statfs error fails open so cache writing still works on unsupported filesystems.
	subCacheFSStats = func(string) (uint64, uint64, error) {
		return 0, 0, errors.New("statfs unsupported")
	}
	written, err = writeSubscriptionCacheFile(dir, cachePath, sub)
	if err != nil || !written {
		t.Fatalf("on statfs error: written=%v err=%v, want true, nil", written, err)
	}
}

func BenchmarkSubscriptionCacheBinCol(b *testing.B) {
	for _, n := range []int{1000, 20000, 100000} {
		rules := make([]*models.SubscriptionRule, n)
		for i := 0; i < n; i++ {
			var id intID.ID
			binary.LittleEndian.PutUint32(id[:], uint32(i+1))
			rules[i] = &models.SubscriptionRule{
				ID:     id,
				Type:   models.RuleTypeNamespace,
				Rule:   fmt.Sprintf("cdn.service-%d.example.com", i),
				Enable: i%50 != 0,
			}
		}
		sub := &models.Subscription{LastUpdate: 1767200000, Rules: rules}
		var sample bytes.Buffer
		if err := writeSubscriptionCache(&sample, sub); err != nil {
			b.Fatal(err)
		}
		path := filepath.Join(b.TempDir(), fmt.Sprintf("sub_%d%s", n, subCacheExt))
		if err := os.WriteFile(path, sample.Bytes(), 0o600); err != nil {
			b.Fatal(err)
		}

		b.Run(fmt.Sprintf("n=%d/Write", n), func(b *testing.B) {
			var buf bytes.Buffer
			buf.Grow(sample.Len() + 1024)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				buf.Reset()
				if err := writeSubscriptionCache(&buf, sub); err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run(fmt.Sprintf("n=%d/Read", n), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _, got, _, err := readSubscriptionCache(path)
				if err != nil {
					b.Fatal(err)
				}
				if len(got) != n {
					b.Fatalf("len=%d", len(got))
				}
			}
		})

		b.Run(fmt.Sprintf("n=%d/Hash", n), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := hashSubscriptionCache(sub); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
