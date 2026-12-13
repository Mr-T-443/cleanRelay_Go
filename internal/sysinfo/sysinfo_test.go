package sysinfo

import (
	"strings"
	"testing"
	"time"
)

func TestNowHeaderAndCompactSummary(t *testing.T) {
	c := NewCollector()
	h1 := c.NowHeader()
	if !strings.HasPrefix(h1, "[HostTime: ") || !strings.Contains(h1, time.Now().Format("2006-01-02")) {
		t.Fatalf("unexpected NowHeader: %q", h1)
	}

	sum := c.CompactSummary()
	if !strings.Contains(sum, "[HostSys static") || !strings.Contains(sum, "OS:") || !strings.Contains(sum, "CPU:") {
		t.Fatalf("unexpected CompactSummary: %q", sum)
	}
	snap := c.Snapshot()
	if snap.Static.Arch == "" || snap.LiveAt.IsZero() {
		t.Fatalf("incomplete Snapshot: %+v", snap)
	}
}

func TestProcessRuntimeMetrics(t *testing.T) {
	rt := ProcessRuntime()
	if rt.PID <= 0 || rt.Goroutines <= 0 || rt.NumCPU <= 0 {
		t.Fatalf("invalid ProcessRuntime core stats: %+v", rt)
	}
	if rt.RSSMB <= 0 || rt.Threads <= 0 || rt.OpenFDs <= 0 {
		t.Fatalf("invalid Linux /proc/self stats: rss=%.1f threads=%d fds=%d", rt.RSSMB, rt.Threads, rt.OpenFDs)
	}
}
