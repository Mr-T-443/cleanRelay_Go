package telemetry

import (
	"fmt"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func TestAuditUsageRetentionAndMetadata(t *testing.T) {
	hub, err := NewHub("debug", false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	// Usage omitted vs provider-exposed
	id1 := hub.StartAudit(AuditEntry{
		Tool: "exec", Mode: "yolo", Target: "uname -a",
		SSHProfile: "openwrt", SSHTarget: "root@192.168.1.1:22",
		Usage: UsageMetrics{ReqBytes: 42},
	})
	hub.UpdateAudit(id1, func(e *AuditEntry) {
		e.Status = "allowed"
		e.Decision = "auto-yolo"
		e.DurationMs = 15
		e.ExecMs = 14
		e.Usage.RespBytes = 128
	})

	inTok, outTok, totTok, cost := int64(100), int64(50), int64(150), 0.0025
	id2 := hub.StartAudit(AuditEntry{
		Tool: "read", Mode: "yolo", Target: "go.mod",
		Usage: UsageMetrics{Model: "gemini", InputTokens: &inTok, OutputTokens: &outTok, TotalTokens: &totTok, CostUSD: &cost, ReqBytes: 20},
	})
	hub.UpdateAudit(id2, func(e *AuditEntry) {
		e.Status = "allowed"
		e.Decision = "auto-yolo"
	})

	list := hub.ListAudit()
	if len(list) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(list))
	}
	assertProviderAndOmittedAudit(t, list)
	assertStatsAndToolMetrics(t, hub)

	for i := range maxAuditEntries + 25 {
		_ = hub.StartAudit(AuditEntry{Tool: "read", Target: fmt.Sprintf("f-%d", i)})
	}
	if got := len(hub.ListAudit()); got != maxAuditEntries {
		t.Fatalf("expected retained audit cap %d, got %d", maxAuditEntries, got)
	}
}

func assertProviderAndOmittedAudit(t *testing.T, list []AuditEntry) {
	t.Helper()
	if list[0].Usage.CostUSD == nil || *list[0].Usage.CostUSD != 0.0025 {
		t.Fatalf("expected provider cost on newest entry: %+v", list[0].Usage)
	}
	if list[0].Usage.Model != "gemini" {
		t.Fatalf("expected model on newest entry: %+v", list[0].Usage)
	}
	if list[1].Usage.InputTokens != nil || list[1].Usage.RespBytes != 128 {
		t.Fatalf("expected nil tokens + exact RespBytes: %+v", list[1].Usage)
	}
	if list[1].SSHProfile != "openwrt" {
		t.Fatalf("expected SSHProfile openwrt, got %q", list[1].SSHProfile)
	}
}

func assertStatsAndToolMetrics(t *testing.T, hub *Hub) {
	t.Helper()
	stats := hub.Stats()
	if stats.TotalTokens != 150 || stats.TotalReqBytes != 62 || stats.TotalRespBytes != 128 {
		t.Fatalf("unexpected cumulative stats: %+v", stats)
	}
	tm := hub.ListToolMetrics()
	if len(tm) != 2 || tm[0].TotalBytes != 170 || tm[0].P95Ms != 15 {
		t.Fatalf("unexpected tool metrics: %+v", tm)
	}
}

func TestTelemetryConcurrentStressProperty(t *testing.T) {
	hub, _ := NewHub("trace", false, true, "")
	defer hub.Close()

	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		lim := rapid.IntRange(-5, 64).Draw(rt, "lim")
		out := Truncate(s, lim)
		if lim > 0 && len(s) > lim && len(out) <= lim {
			rt.Fatalf("expected truncation marker when overflowing")
		}
	})

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := range 25 {
				id := hub.StartAudit(AuditEntry{Tool: "exec", Target: fmt.Sprintf("%d-%d", gid, i)})
				hub.UpdateAudit(id, func(e *AuditEntry) { e.Status = "allowed"; e.DurationMs = int64(i) })
			}
		}(g)
	}
	wg.Wait()
}

func TestFullUntruncatedAuditAndEstimatedTokens(t *testing.T) {
	hub, err := NewHub("trace", false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	bigArgs := `{"content":"` + string(make([]byte, 20_000)) + `"}`
	bigRes := string(make([]byte, 40_000))
	id := hub.StartAudit(AuditEntry{
		Tool: "write", Mode: "yolo", Target: "big.txt",
		SessionID: "sess-a", Device: "openwrt", WorkingDir: "/srv", Paths: []string{"big.txt"},
		Args: bigArgs, Usage: UsageMetrics{ReqBytes: len(bigArgs)},
	})
	hub.UpdateAudit(id, func(e *AuditEntry) {
		e.Status = "allowed"
		e.DurationMs = 7
		e.Result = bigRes
		e.Usage.RespBytes = len(bigRes)
	})

	sum := hub.ListAudit()[0]
	if !sum.ArgsClipped || !sum.ResultClipped || sum.ArgsLen != len(bigArgs) || sum.ResultLen != len(bigRes) {
		t.Fatalf("expected summary clipping flags + exact lengths, got %+v", sum)
	}
	full, ok := hub.GetAudit(id)
	if !ok || len(full.Args) != len(bigArgs) || len(full.Result) != len(bigRes) {
		t.Fatalf("GetAudit returned truncated payload: ok=%v args=%d res=%d", ok, len(full.Args), len(full.Result))
	}
	assertEstimatedToolTokens(t, full, hub)
}

func assertEstimatedToolTokens(t *testing.T, full AuditEntry, hub *Hub) {
	t.Helper()
	if full.Usage.TokenSource != "estimated" || full.Usage.EstInputTokens <= 0 || full.Usage.EstOutputTokens <= 0 {
		t.Fatalf("expected estimated tokens, got %+v", full.Usage)
	}
	tm := hub.ListToolMetrics()[0]
	if tm.EstimatedInputTokens == 0 || tm.EstimatedOutputTokens == 0 || tm.InputTokens != tm.EstimatedInputTokens {
		t.Fatalf("unexpected tool token metrics: %+v", tm)
	}
}

func TestStructuredLogsResizeAndFilter(t *testing.T) {
	hub, err := NewHub("trace", false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()

	hub.LogCtx(LevelInfo, "OK", LogContext{SessionID: "sess-a", Device: "openwrt", Tool: "write"}, "completed write")
	hub.SetMaxLogs(300)
	if hub.MaxLogs() != 300 {
		t.Fatalf("expected max logs 300, got %d", hub.MaxLogs())
	}
	filtered := hub.FilterLogs("info", "OK", "openwrt", "sess-a", "write", "", 10)
	if len(filtered) == 0 || filtered[0].Device != "openwrt" {
		t.Fatalf("expected structured filtered log, got %+v", filtered)
	}
}

func TestPolicyDecisionsSeparateFromErrors(t *testing.T) {
	h, err := NewHub("debug", false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for _, status := range []string{"allowed", "blocked_readonly", "denied", "blocked_safety", "error"} {
		id := h.StartAudit(AuditEntry{Tool: "read"})
		h.UpdateAudit(id, func(e *AuditEntry) { e.Status = status })
	}
	s := h.Stats()
	if s.TotalErrors != 1 || s.TotalDenied != 1 || s.TotalBlocked != 2 || s.ErrorRatePct != 20 {
		t.Fatal(s)
	}
}
