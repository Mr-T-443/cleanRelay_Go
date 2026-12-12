package sysinfo

import (
	"os"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

const runtimeCacheTTL = 1 * time.Second

var (
	rtMu         sync.Mutex
	rtLastAt     time.Time
	rtCached     RuntimeStats
	rtRefreshing atomic.Bool
	selfProc     *process.Process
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

// ProcessRuntime samples Go runtime (via zero-STW runtime/metrics) and OS process metrics
// with a 1s stale-while-revalidate cache so /api/state never stalls on /proc or GC pauses.
func ProcessRuntime() RuntimeStats {
	rtMu.Lock()
	if !rtLastAt.IsZero() {
		snap := rtCached
		stale := time.Since(rtLastAt) >= runtimeCacheTTL
		rtMu.Unlock()
		snap.Goroutines = runtime.NumGoroutine()
		if stale && rtRefreshing.CompareAndSwap(false, true) {
			go refreshProcessRuntimeAsync()
		}
		return snap
	}
	snap := sampleRuntimeLocked()
	rtCached = snap
	rtLastAt = time.Now()
	rtMu.Unlock()
	return snap
}

func refreshProcessRuntimeAsync() {
	defer rtRefreshing.Store(false)
	rtMu.Lock()
	rtCached = sampleRuntimeLocked()
	rtLastAt = time.Now()
	rtMu.Unlock()
}

func sampleRuntimeLocked() RuntimeStats {
	samples := [10]metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/memory/classes/metadata/mcache/inuse:bytes"},
		{Name: "/memory/classes/execution/stacks:bytes"},
		{Name: "/gc/heap/goal:bytes"},
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/gc/heap/objects:objects"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(samples[:])
	heapAlloc := metricUint64(samples[1])
	heapInuse := heapAlloc + metricUint64(samples[2])
	stackInuse := metricUint64(samples[4])
	rssMB, cpuPct, fds, threads := sampleSelfProcessLocked()
	return RuntimeStats{
		PID:           os.Getpid(),
		GoVersion:     runtime.Version(),
		NumCPU:        runtime.NumCPU(),
		HeapAllocMB:   round1Dec(float64(heapAlloc) / (1024 * 1024)),
		HeapInuseMB:   round1Dec(float64(heapInuse) / (1024 * 1024)),
		StackInuseMB:  round1Dec(float64(stackInuse) / (1024 * 1024)),
		NextGCMB:      round1Dec(float64(metricUint64(samples[5])) / (1024 * 1024)),
		TotalAllocMB:  round1Dec(float64(metricUint64(samples[6])) / (1024 * 1024)),
		SysMB:         round1Dec(float64(metricUint64(samples[7])) / (1024 * 1024)),
		RSSMB:         rssMB,
		ProcessCPUPct: cpuPct,
		OpenFDs:       fds,
		Threads:       threads,
		HeapObjects:   metricUint64(samples[8]),
		Goroutines:    runtime.NumGoroutine(),
		NumGC:         uint32(metricUint64(samples[9])),
	}
}

func metricUint64(s metrics.Sample) uint64 {
	if s.Value.Kind() == metrics.KindUint64 {
		return s.Value.Uint64()
	}
	return 0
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
