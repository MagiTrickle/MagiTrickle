package main

import "testing"

func TestGCPolicy(t *testing.T) {
	tests := []struct {
		name      string
		totalRAM  uint64
		wantGC    int
		wantLimit int64
	}{
		{name: "zero", totalRAM: 0, wantGC: 0, wantLimit: 0},
		{name: "32MiB", totalRAM: 32 * mib, wantGC: 50, wantLimit: 16 * mib},
		{name: "64MiB", totalRAM: 64 * mib, wantGC: 50, wantLimit: (64 * mib) / 3},
		{name: "128MiB", totalRAM: 128 * mib, wantGC: 50, wantLimit: (128 * mib) / 3},
		{name: "256MiB", totalRAM: 256 * mib, wantGC: 50, wantLimit: (256 * mib) / 3},
		{name: "512MiB", totalRAM: 512 * mib, wantGC: 0, wantLimit: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gc, limit := gcPolicy(tt.totalRAM)
			if gc != tt.wantGC || limit != tt.wantLimit {
				t.Fatalf("gcPolicy(%d) = (%d, %d), want (%d, %d)", tt.totalRAM, gc, limit, tt.wantGC, tt.wantLimit)
			}
		})
	}
}
