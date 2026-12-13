package sysinfo

import (
	"math"
	"os"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"
)

const runtimeCacheTTL = 1 * time.Second

var (
	rtMu            sync.Mutex
	rtLastAt        time.Time
	rtCached        RuntimeStats
	rtRefreshing    atomic.Bool
	rtPrevGCCounts  []uint64
	rtLastGCPauseMs float64
	rtMetricSamples = [13]metrics.Sample{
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
		{Name: "/sched/pauses/total/gc:seconds"},
		{Name: "/cpu/classes/gc/total:cpu-seconds"},
		{Name: "/cpu/classes/total:cpu-seconds"},
	}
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
	metrics.Read(rtMetricSamples[:])
	heapAlloc := metricUint64(rtMetricSamples[1])
	heapInuse := heapAlloc + metricUint64(rtMetricSamples[2])
	stackInuse := metricUint64(rtMetricSamples[4])
	lastPauseMs := extractLastGCPauseMsLocked(rtMetricSamples[10])
	gcCPUPct := computeGCCPUPct(rtMetricSamples[11], rtMetricSamples[12])
	rssMB, cpuPct, fds, threads := sampleSelfProcessLocked()
	return RuntimeStats{
		PID:           os.Getpid(),
		GoVersion:     runtime.Version(),
		NumCPU:        runtime.NumCPU(),
		HeapAllocMB:   round1Dec(float64(heapAlloc) / (1024 * 1024)),
		HeapInuseMB:   round1Dec(float64(heapInuse) / (1024 * 1024)),
		StackInuseMB:  round1Dec(float64(stackInuse) / (1024 * 1024)),
		NextGCMB:      round1Dec(float64(metricUint64(rtMetricSamples[5])) / (1024 * 1024)),
		TotalAllocMB:  round1Dec(float64(metricUint64(rtMetricSamples[6])) / (1024 * 1024)),
		SysMB:         round1Dec(float64(metricUint64(rtMetricSamples[7])) / (1024 * 1024)),
		RSSMB:         rssMB,
		ProcessCPUPct: cpuPct,
		OpenFDs:       fds,
		Threads:       threads,
		HeapObjects:   metricUint64(rtMetricSamples[8]),
		Goroutines:    runtime.NumGoroutine(),
		NumGC:         uint32(metricUint64(rtMetricSamples[9])),
		LastGCPauseM:  lastPauseMs,
		GCCPUPct:      gcCPUPct,
	}
}

func metricUint64(s metrics.Sample) uint64 {
	if s.Value.Kind() == metrics.KindUint64 {
		return s.Value.Uint64()
	}
	return 0
}

func metricFloat64(s metrics.Sample) float64 {
	if s.Value.Kind() == metrics.KindFloat64 {
		return s.Value.Float64()
	}
	return 0
}

func computeGCCPUPct(gcSample, totalSample metrics.Sample) float64 {
	gcSec := metricFloat64(gcSample)
	totalSec := metricFloat64(totalSample)
	if totalSec <= 0 || gcSec < 0 {
		return 0
	}
	return round2Dec((gcSec / totalSec) * 100.0)
}

func extractLastGCPauseMsLocked(s metrics.Sample) float64 {
	if s.Value.Kind() != metrics.KindFloat64Histogram {
		return rtLastGCPauseMs
	}
	h := s.Value.Float64Histogram()
	if h == nil || len(h.Counts) == 0 || len(h.Buckets) < len(h.Counts)+1 {
		return rtLastGCPauseMs
	}
	if len(rtPrevGCCounts) != len(h.Counts) {
		rtPrevGCCounts = make([]uint64, len(h.Counts))
	}
	highestIdx := -1
	for i, c := range h.Counts {
		if c > rtPrevGCCounts[i] {
			highestIdx = i
		}
		rtPrevGCCounts[i] = c
	}
	if highestIdx >= 0 {
		rtLastGCPauseMs = round2Dec(histogramBucketSeconds(h.Buckets[highestIdx], h.Buckets[highestIdx+1]) * 1000.0)
	}
	return rtLastGCPauseMs
}

func histogramBucketSeconds(lo, hi float64) float64 {
	if math.IsInf(hi, 0) {
		return max(0.0, lo)
	}
	if lo <= 0 || math.IsInf(lo, 0) {
		return max(0.0, hi)
	}
	return (lo + hi) * 0.5
}

func round1Dec(v float64) float64 {
	return float64(int(v*10)) / 10
}

func round2Dec(v float64) float64 {
	return float64(int(v*100)) / 100
}
