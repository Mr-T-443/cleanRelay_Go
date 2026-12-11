package execx

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"
)

func parseTermHeader(t *testing.T, raw string) (TerminalResponseHeader, string) {
	t.Helper()
	line, body, _ := strings.Cut(raw, "\n")
	var hdr TerminalResponseHeader
	if err := json.Unmarshal([]byte(line), &hdr); err != nil {
		t.Fatalf("expected JSON terminal header on line 1, got %q: %v", line, err)
	}
	return hdr, body
}

func TestEncodeKeys(t *testing.T) {
	got := EncodeKeys([]string{"Ctrl+C", "Enter", "Up", "Tab", "Esc", "ctrl+z", "literal"})
	want := "\x03\r\x1b[A\t\x1b\x1aliteral"
	if got != want {
		t.Fatalf("EncodeKeys = %q, want %q", got, want)
	}
}

func TestRingBufferMonotonicSeqAcrossRollover(t *testing.T) {
	rb := ringBuffer{capBytes: 4096}
	_, _ = rb.Write([]byte(strings.Repeat("A", 3000)))
	_, _ = rb.Write([]byte(strings.Repeat("B", 3000)))
	if rb.TotalBytes() != 6000 {
		t.Fatalf("TotalBytes = %d, want 6000", rb.TotalBytes())
	}
	delta, nextSeq, dropped := rb.ReadFromSeq(100)
	if nextSeq != 6000 || dropped == 0 || len(delta) != 4096 {
		t.Fatalf("ReadFromSeq(100) = len=%d nextSeq=%d dropped=%d", len(delta), nextSeq, dropped)
	}
	delta2, nextSeq2, dropped2 := rb.ReadFromSeq(nextSeq)
	if delta2 != "" || nextSeq2 != 6000 || dropped2 != 0 {
		t.Fatalf("subsequent read = (%q, %d, %d), want empty", delta2, nextSeq2, dropped2)
	}
}

func TestVTEmulatorProgressBarAndViews(t *testing.T) {
	se := &sessionEntry{
		id: "sess-test", kind: "pty", status: "running",
		startedAt: time.Now(), log: ringBuffer{capBytes: 65536},
	}
	initTerminalEmulator(se, 80, 24)
	defer se.closeEmulator()

	_, _ = se.Write([]byte("line1\r\n10%\r50%\r100% done\r\nline3 alpha\r\nline4 beta\r\n"))
	_, _ = se.Write([]byte("\x1b]7;file://host/tmp/work\x07\x1b]133;D;0\x07"))

	assertVTScreenAndOSC(t, se)
	assertVTRangeAndSearchViews(t, se)
}

func assertVTScreenAndOSC(t *testing.T, se *sessionEntry) {
	t.Helper()
	screen, row, col, alt := se.renderScreenText()
	if alt || row < 1 || col < 1 {
		t.Fatalf("unexpected screen state alt=%v row=%d col=%d", alt, row, col)
	}
	if strings.Contains(screen, "10%") || !strings.Contains(screen, "100% done") {
		t.Fatalf("expected VT screen to collapse progress bar, got:\n%s", screen)
	}
	snap := se.snapshot()
	if snap.CWD != "/tmp/work" || snap.ShellState != "prompt" {
		t.Fatalf("OSC state mismatch: cwd=%q shell=%q", snap.CWD, snap.ShellState)
	}
}

func assertVTRangeAndSearchViews(t *testing.T, se *sessionEntry) {
	t.Helper()
	mgr := NewManager(nil)
	rangeOut := mgr.renderSessionView(se, ReadViewOpts{View: "range", Start: 2, End: 3}, false, false)
	rh, rb := parseTermHeader(t, rangeOut)
	if rh.View != "range" || rh.Lines != 2 || !strings.Contains(rb, "2 | 100% done") {
		t.Fatalf("unexpected range view hdr=%+v body=%q", rh, rb)
	}
	searchOut := mgr.renderSessionView(se, ReadViewOpts{View: "search", Pattern: "alpha"}, false, false)
	sh, sb := parseTermHeader(t, searchOut)
	if sh.View != "search" || sh.Lines != 1 || !strings.Contains(sb, "line3 alpha") {
		t.Fatalf("unexpected search view hdr=%+v body=%q", sh, sb)
	}
}

func TestInteractiveSessionWaitLockNoticeRespawn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	mgr := NewManager(nil)
	defer mgr.StopAll()
	ctx := context.Background()

	id := startNamedTestShell(t, ctx, mgr, "build-box")
	assertWaitForToken(t, ctx, mgr, id, "READY_TOKEN_42")
	assertHumanLockBehavior(t, ctx, mgr, id)
	assertExitNoticeAndRespawn(t, ctx, mgr, id)
}

func startNamedTestShell(t *testing.T, ctx context.Context, mgr *Manager, name string) string {
	t.Helper()
	out, err := mgr.Execute(ctx, ExecParams{
		Action: "start", Name: name, Cmd: "sh", WaitMs: 2000, IdleMs: 150, Cols: 80, Rows: 24,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	hdr, _ := parseTermHeader(t, out)
	if !hdr.OK || hdr.ID == "" || hdr.Name != name {
		t.Fatalf("unexpected start header: %+v", hdr)
	}
	return hdr.ID
}

func assertWaitForToken(t *testing.T, ctx context.Context, mgr *Manager, id, token string) {
	t.Helper()
	sendOut, err := mgr.Execute(ctx, ExecParams{
		Action: "send", ID: id, Input: "echo " + token, Keys: []string{"Enter"}, WaitFor: token, WaitMs: 3000,
	}, "")
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	hdr, body := parseTermHeader(t, sendOut)
	if !hdr.Matched || !strings.Contains(body, token) {
		t.Fatalf("expected wait_for match, hdr=%+v body=%q", hdr, body)
	}
}

func assertHumanLockBehavior(t *testing.T, ctx context.Context, mgr *Manager, id string) {
	t.Helper()
	if snap, err := mgr.SetHumanLock(id, true); err != nil || !snap.HumanLocked {
		t.Fatalf("SetHumanLock failed: snap=%+v err=%v", snap, err)
	}
	if _, err := mgr.Execute(ctx, ExecParams{Action: "send", ID: id, Input: "echo blocked\n"}, ""); err == nil {
		t.Fatalf("expected human lock error on AI send")
	}
	if _, err := mgr.Execute(ctx, ExecParams{Action: "kill", ID: id}, ""); err == nil {
		t.Fatalf("expected human lock error on AI kill")
	}
	readOut, err := mgr.Execute(ctx, ExecParams{Action: "read", ID: id, View: "tail", Lines: 10}, "")
	if err != nil {
		t.Fatalf("AI read failed while human-locked: %v", err)
	}
	if rh, _ := parseTermHeader(t, readOut); !rh.HumanLocked {
		t.Fatalf("expected human_locked=true in read header: %+v", rh)
	}
	if err := mgr.WriteInput(id, "echo from-webui\n"); err != nil {
		t.Fatalf("WebUI WriteInput failed while human-locked: %v", err)
	}
	if _, err := mgr.SetHumanLock(id, false); err != nil {
		t.Fatalf("unlock failed: %v", err)
	}
}

func assertExitNoticeAndRespawn(t *testing.T, ctx context.Context, mgr *Manager, id string) {
	t.Helper()
	if _, err := mgr.Execute(ctx, ExecParams{
		Action: "send", ID: id, Input: "exit 0", Keys: []string{"Enter"}, WaitMs: 3000,
	}, ""); err != nil {
		t.Fatalf("exit send failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !mgr.HasNotices() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	notices := mgr.DrainNotices()
	if len(notices) == 0 || notices[0].SessionID != id {
		t.Fatalf("expected exit notice for %s, got %+v", id, notices)
	}
	if !strings.Contains(FormatTerminalNotices(notices), id) {
		t.Fatalf("unexpected formatted notice")
	}
	respawned, err := mgr.RespawnSession(ctx, id, t.TempDir())
	if err != nil || respawned.ID == "" || respawned.Name != "build-box" {
		t.Fatalf("RespawnSession = (%+v, %v)", respawned, err)
	}
}

func BenchmarkVTEmulatorWriteAndScreen(b *testing.B) {
	se := &sessionEntry{
		id: "bench-vt", kind: "pty", status: "running",
		startedAt: time.Now(), log: ringBuffer{capBytes: 65536},
	}
	initTerminalEmulator(se, 120, 36)
	defer se.closeEmulator()
	payload := []byte("\x1b[32mbuilding target\x1b[0m 42%\r\x1b[32mbuilding target\x1b[0m 100%\r\n")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = se.Write(payload)
		_, _, _, _ = se.renderScreenText()
	}
}
