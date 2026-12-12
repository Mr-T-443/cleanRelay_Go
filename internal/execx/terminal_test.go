package execx

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRingBufferRolloverAndSnapshot(t *testing.T) {
	rb := ringBuffer{capBytes: 4096}
	_, _ = rb.Write([]byte(strings.Repeat("A", 3000)))
	_, _ = rb.Write([]byte(strings.Repeat("B", 3000)))
	if rb.TotalBytes() != 6000 {
		t.Fatalf("TotalBytes = %d, want 6000", rb.TotalBytes())
	}
	snap := rb.Snapshot()
	if len(snap) != 4096 || !strings.HasSuffix(string(snap), strings.Repeat("B", 3000)) {
		t.Fatalf("unexpected snapshot len=%d", len(snap))
	}
	tail := rb.Tail(10)
	if tail != strings.Repeat("B", 10) {
		t.Fatalf("unexpected tail %q", tail)
	}
}

func TestWebSessionLifecycleAndRespawn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	mgr := NewManager(nil)
	defer mgr.StopAll()
	ctx := context.Background()
	dir := t.TempDir()

	snap := mustStartAndConfigureWebTerm(t, ctx, mgr, dir)
	assertWebTermIO(t, mgr, snap.ID, "WEB_TERM_OK_99")
	assertWebTermKillRespawnRemove(t, ctx, mgr, snap.ID, dir)
}

func mustStartAndConfigureWebTerm(t *testing.T, ctx context.Context, mgr *Manager, dir string) SessionSnapshot {
	t.Helper()
	snap, err := mgr.StartWebSession(ctx, "local", "", dir, 80, 24)
	if err != nil || snap.ID == "" {
		t.Fatalf("StartWebSession failed: snap=%+v err=%v", snap, err)
	}
	named, err := mgr.SetSessionName(snap.ID, "dev-shell")
	if err != nil || named.Name != "dev-shell" {
		t.Fatalf("SetSessionName failed: %+v err=%v", named, err)
	}
	if err := mgr.Resize(snap.ID, 100, 32); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}
	return named
}

func assertWebTermIO(t *testing.T, mgr *Manager, id, marker string) {
	t.Helper()
	_, ch, unsub, _, err := mgr.SubscribeSession(id)
	if err != nil {
		t.Fatalf("SubscribeSession failed: %v", err)
	}
	defer unsub()
	if err := mgr.WriteInput(id, "echo "+marker+"\n"); err != nil {
		t.Fatalf("WriteInput failed: %v", err)
	}
	var buf strings.Builder
	deadline := time.After(3 * time.Second)
	for !strings.Contains(buf.String(), marker) {
		select {
		case chunk := <-ch:
			buf.Write(chunk)
		case <-deadline:
			t.Fatalf("timed out waiting for WebUI terminal output, got %q", buf.String())
		}
	}
}

func assertWebTermKillRespawnRemove(t *testing.T, ctx context.Context, mgr *Manager, id, dir string) {
	t.Helper()
	if err := mgr.Kill(id); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
	respawned, err := mgr.RespawnSession(ctx, id, dir)
	if err != nil || respawned.ID == "" || respawned.Name != "dev-shell" {
		t.Fatalf("RespawnSession = (%+v, %v)", respawned, err)
	}
	if err := mgr.RemoveSession(id); err != nil {
		t.Fatalf("RemoveSession failed: %v", err)
	}
}
