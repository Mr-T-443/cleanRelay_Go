package execx

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"cleanrelay/internal/config"
)

func TestRunOnceAndUnifiedCancel(t *testing.T) {
	m := NewManager(nil)
	defer m.StopAll()
	dir := t.TempDir()

	out, err := m.Execute(context.Background(), ExecParams{Cmd: "echo hello-exec"}, dir)
	if err != nil || !strings.Contains(out, "hello-exec") || !strings.Contains(out, "Exit code: 0") {
		t.Fatalf("RunOnce got %q err=%v", out, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	assertCancelRunningCommand(t, m, dir)
}

func assertCancelRunningCommand(t *testing.T, m *Manager, dir string) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, runErr := m.Execute(context.Background(), ExecParams{Cmd: "sleep 30", TimeoutSec: 60}, dir)
		done <- runErr
	}()
	activeID := waitForActiveExecID(t, m, dir)
	cancelOut, err := m.Execute(context.Background(), ExecParams{Action: "cancel", ID: activeID}, dir)
	if err != nil || !strings.Contains(cancelOut, activeID) {
		t.Fatalf("cancel failed: out=%q err=%v", cancelOut, err)
	}
	select {
	case runErr := <-done:
		if runErr == nil {
			t.Fatal("expected error from cancelled command")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled command did not exit promptly")
	}
}

func waitForActiveExecID(t *testing.T, m *Manager, dir string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		listRaw, lErr := m.Execute(context.Background(), ExecParams{Action: "list"}, dir)
		if lErr != nil {
			t.Fatalf("list failed: %v", lErr)
		}
		var parsed struct {
			Count  int          `json:"count"`
			Active []ActiveExec `json:"active"`
		}
		if json.Unmarshal([]byte(listRaw), &parsed) == nil && parsed.Count == 1 {
			return parsed.Active[0].ID
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("expected running command in action=list")
	return ""
}

func TestWrapRemoteCommandAndSessionEviction(t *testing.T) {
	if got := wrapRemoteCommand("ls -la", "/srv/app"); got != "cd '/srv/app' && ls -la" {
		t.Fatalf("unexpected wrapped cmd: %q", got)
	}
	if got := effectiveRemoteDir("", "/root"); got != "/root" {
		t.Fatalf("expected default cwd /root, got %q", got)
	}
	m := NewManager(nil)
	m.ConfigureTerminal(config.TerminalConfig{MaxTerminals: 2, RingBytes: 8192})
	for i := range 3 {
		se := &sessionEntry{
			id:        fmt.Sprintf("s-%d", i),
			status:    "exited",
			startedAt: time.Now().Add(time.Duration(i) * time.Second),
		}
		m.registerSession(se)
	}
	if len(m.List()) != 2 {
		t.Fatalf("expected evicted session list length 2, got %d", len(m.List()))
	}
}
