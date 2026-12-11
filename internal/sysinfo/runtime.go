package sysinfo

import (
	"os"
	"runtime"
	"sync"
	"time"
)

const runtimeCacheTTL = 1 * time.Second

var (
	rtMu     sync.Mutex
	rtLastAt time.Time
	rtCached RuntimeStats
)

// RuntimeStats reports lightweight Go process memory, goroutine, GC, and process metadata.
type RuntimeStats struct {
	PID          int     `json:"pid"`
	GoVersion    string  `json:"go_version"`
	NumCPU       int     `json:"num_cpu"`
	HeapAllocMB  float64 `json:"heap_alloc_mb"`
	SysMB        float64 `json:"sys_mb"`
	HeapObjects  uint64  `json:"heap_objects"`
	Goroutines   int     `json:"goroutines"`
	NumGC        uint32  `json:"num_gc"`
	LastGCPauseM float64 `json:"last_gc_pause_ms"`
}

// ProcessRuntime samples Go runtime memory and goroutine counts with a 1s TTL cache
// to avoid stop-the-world runtime.ReadMemStats pauses under concurrent /api/state traffic.
func ProcessRuntime() RuntimeStats {
	rtMu.Lock()
	defer rtMu.Unlock()
	if !rtLastAt.IsZero() && time.Since(rtLastAt) < runtimeCacheTTL {
		snap := rtCached
		snap.Goroutines = runtime.NumGoroutine()
		return snap
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var pauseMs float64
	if ms.NumGC > 0 {
		idx := (ms.NumGC + 255) % 256
		pauseMs = float64(ms.PauseNs[idx]) / 1e6
	}
	rtCached = RuntimeStats{
		PID:          os.Getpid(),
		GoVersion:    runtime.Version(),
		NumCPU:       runtime.NumCPU(),
		HeapAllocMB:  round1Dec(float64(ms.HeapAlloc) / (1024 * 1024)),
		SysMB:        round1Dec(float64(ms.Sys) / (1024 * 1024)),
		HeapObjects:  ms.HeapObjects,
		Goroutines:   runtime.NumGoroutine(),
		NumGC:        ms.NumGC,
		LastGCPauseM: round2Dec(pauseMs),
	}
	rtLastAt = time.Now()
	return rtCached
}

func round1Dec(v float64) float64 {
	return float64(int(v*10)) / 10
}

func round2Dec(v float64) float64 {
	return float64(int(v*100)) / 100
}
