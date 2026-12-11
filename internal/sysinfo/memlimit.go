package sysinfo

import (
	"os"
	"runtime"
	"runtime/debug"

	"github.com/shirou/gopsutil/v4/mem"
)

const (
	mib              = 1024 * 1024
	gib              = 1024 * mib
	minSoftMemLimit  = 64 * mib
	mobileSoftLimit  = 128 * mib
	midSoftMemLimit  = 256 * mib
	highSoftMemLimit = 512 * mib
)

// ApplyAdaptiveMemoryLimit configures a conservative Go soft memory limit (GOMEMLIMIT)
// scaled to host RAM and platform (Android / low-RAM edge devices vs desktop/server)
// unless the user already configured GOMEMLIMIT explicitly.
// Returns the applied limit in bytes (0 if left at user override).
func ApplyAdaptiveMemoryLimit() int64 {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0
	}
	var totalBytes uint64
	if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
		totalBytes = vm.Total
	}
	limit := computeAdaptiveMemLimit(runtime.GOOS, totalBytes)
	debug.SetMemoryLimit(limit)
	return limit
}

func computeAdaptiveMemLimit(goos string, totalRAMBytes uint64) int64 {
	if goos == "android" {
		if totalRAMBytes > 0 {
			return clampInt64(int64(totalRAMBytes/8), minSoftMemLimit, mobileSoftLimit)
		}
		return mobileSoftLimit
	}
	if totalRAMBytes == 0 {
		return midSoftMemLimit
	}
	switch {
	case totalRAMBytes <= 2*gib:
		return clampInt64(int64(totalRAMBytes/6), minSoftMemLimit, mobileSoftLimit)
	case totalRAMBytes <= 8*gib:
		return midSoftMemLimit
	default:
		return highSoftMemLimit
	}
}

func clampInt64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
