package sysinfo

import (
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

const runtimeCacheTTL = 1 * time.Second

var (
	rtMu     sync.Mutex
	rtLastAt time.Time
	rtCached RuntimeStats
	selfProc *process.Process
)

// RuntimeStats reports Go process memory, goroutines, GC, CPU, RSS, and FD telemetry.
type RuntimeStats struct {
	PID           int     `json:"pid"`
	GoVersion     string  `json:"go_version"`
	NumCPU        int     `json:"num_cpu"`
	HeapAllocMB   float64 `json:"heap_alloc_mb"`
	HeapInuseMB   float64 `json:"heap_inuse_mb"`
	StackInuseMB  float64 `json:"stack_inuse_mb"`
	NextGCMB      float64 `json:"next_gc_mb"`
	TotalAllocMB  float64 `json:"total_alloc_mb"`
	SysMB         float64 `json:"sys_mb"`
	RSSMB         float64 `json:"rss_mb"`
	ProcessCPUPct float64 `json:"process_cpu_pct"`
	OpenFDs       int32   `json:"open_fds"`
	Threads       int32   `json:"threads"`
	HeapObjects   uint64  `json:"heap_objects"`
	Goroutines    int     `json:"goroutines"`
	NumGC         uint32  `json:"num_gc"`
	LastGCPauseM  float64 `json:"last_gc_pause_ms"`
	GCCPUPct      float64 `json:"gc_cpu_pct"`
}

// ProcessRuntime samples Go runtime and OS process metrics with a 1s TTL cache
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
	rssMB, cpuPct, fds, threads := sampleSelfProcessLocked()
	rtCached = RuntimeStats{
		PID:           os.Getpid(),
		GoVersion:     runtime.Version(),
		NumCPU:        runtime.NumCPU(),
		HeapAllocMB:   round1Dec(float64(ms.HeapAlloc) / (1024 * 1024)),
		HeapInuseMB:   round1Dec(float64(ms.HeapInuse) / (1024 * 1024)),
		StackInuseMB:  round1Dec(float64(ms.StackInuse) / (1024 * 1024)),
		NextGCMB:      round1Dec(float64(ms.NextGC) / (1024 * 1024)),
		TotalAllocMB:  round1Dec(float64(ms.TotalAlloc) / (1024 * 1024)),
		SysMB:         round1Dec(float64(ms.Sys) / (1024 * 1024)),
		RSSMB:         rssMB,
		ProcessCPUPct: cpuPct,
		OpenFDs:       fds,
		Threads:       threads,
		HeapObjects:   ms.HeapObjects,
		Goroutines:    runtime.NumGoroutine(),
		NumGC:         ms.NumGC,
		LastGCPauseM:  round2Dec(pauseMs),
		GCCPUPct:      round2Dec(ms.GCCPUFraction * 100),
	}
	rtLastAt = time.Now()
	return rtCached
}

func sampleSelfProcessLocked() (float64, float64, int32, int32) {
	if selfProc == nil {
		if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
			selfProc = p
		}
	}
	if selfProc == nil {
		return 0, 0, 0, 0
	}
	var rssMB, cpuPct float64
	var fds, threads int32
	if mi, err := selfProc.MemoryInfo(); err == nil && mi != nil {
		rssMB = round1Dec(float64(mi.RSS) / (1024 * 1024))
	}
	if pct, err := selfProc.Percent(0); err == nil {
		cpuPct = round1Dec(pct)
	}
	if n, err := selfProc.NumFDs(); err == nil {
		fds = n
	}
	if t, err := selfProc.NumThreads(); err == nil {
		threads = t
	}
	return rssMB, cpuPct, fds, threads
}

func round1Dec(v float64) float64 {
	return float64(int(v*10)) / 10
}

func round2Dec(v float64) float64 {
	return float64(int(v*100)) / 100
}
