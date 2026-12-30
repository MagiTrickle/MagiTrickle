package main

import (
	"os"
	"runtime/debug"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

const (
	mib                = 1024 * 1024
	lowRAMThreshold    = 256 * mib
	lowRAMGCPercent    = 50
	minAutoMemoryLimit = 16 * mib
)

// gcPolicy picks low-RAM GC defaults for routers with <= 256 MiB RAM, leaving
// larger systems on Go's defaults.
func gcPolicy(totalRAM uint64) (gcPercent int, memLimit int64) {
	if totalRAM == 0 || totalRAM > lowRAMThreshold {
		return 0, 0
	}
	limit := int64(totalRAM / 3)
	if limit < minAutoMemoryLimit {
		limit = minAutoMemoryLimit
	}
	return lowRAMGCPercent, limit
}

func configureGC() {
	configureGCWith(unix.Sysinfo, debug.SetGCPercent, debug.SetMemoryLimit)
}

func configureGCWith(sysinfo func(*unix.Sysinfo_t) error, setGC func(int) int, setLimit func(int64) int64) {
	var info unix.Sysinfo_t
	if err := sysinfo(&info); err != nil {
		return
	}
	totalRAM := uint64(info.Totalram) * uint64(info.Unit)
	gcPercent, memLimit := gcPolicy(totalRAM)
	if gcPercent == 0 && memLimit == 0 {
		return
	}

	appliedGC := 0
	if gcPercent > 0 && os.Getenv("GOGC") == "" {
		setGC(gcPercent)
		appliedGC = gcPercent
	}
	var appliedLimit int64
	if memLimit > 0 && os.Getenv("GOMEMLIMIT") == "" {
		setLimit(memLimit)
		appliedLimit = memLimit
	}
	if appliedGC > 0 || appliedLimit > 0 {
		ev := log.Info().Uint64("totalRAMMiB", totalRAM/mib)
		if appliedGC > 0 {
			ev = ev.Int("gogc", appliedGC)
		}
		if appliedLimit > 0 {
			ev = ev.Int64("gomemlimitMiB", appliedLimit/mib)
		}
		ev.Msg("configured low-memory GC limits")
	}
}
