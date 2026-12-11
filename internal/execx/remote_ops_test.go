package execx

import (
	"context"
	"strings"
	"testing"
)

func TestShellQuoteStripANSIAndSudoGuard(t *testing.T) {
	q := ShellQuote("hello 'world' $HOME `id`")
	if q != `'hello '\''world'\'' $HOME `+"`id`'" {
		t.Fatalf("unexpected ShellQuote: %s", q)
	}
	stripped := StripANSI("\x1b[32mok\x1b[0m \x1b]0;title\x07done")
	if stripped != "ok done" {
		t.Fatalf("StripANSI mismatch: %q", stripped)
	}

	mgr := NewManager(nil)
	defer mgr.StopAll()
	if _, err := mgr.Execute(context.Background(), ExecParams{Cmd: "id", Elevated: true}, t.TempDir()); err == nil {
		t.Fatal("expected elevated exec to be denied when allow_sudo is false")
	}

	wrapped, err := mgr.wrapElevatedCommand("echo hi", true, "openwrt")
	if err != nil || !strings.HasPrefix(wrapped, "sudo -n sh -c ") {
		t.Fatalf("unexpected wrapped command: %q err=%v", wrapped, err)
	}
}

func TestSignalAndKillElevated(t *testing.T) {
	mgr := NewManager(nil)
	defer mgr.StopAll()
	dir := t.TempDir()
	out, err := mgr.Execute(context.Background(), ExecParams{Action: "start", Cmd: "sleep 30", WaitMs: 50}, dir)
	if err != nil || !strings.Contains(out, "sess-") {
		t.Fatalf("start session failed: %q err=%v", out, err)
	}
	list := mgr.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 session, got %d", len(list))
	}
	id := list[0].ID
	if err := mgr.Resize(id, 100, 30); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}
	if err := mgr.Signal(id, "SIGINT"); err != nil {
		t.Fatalf("Signal SIGINT failed: %v", err)
	}
	if err := mgr.Kill(id); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
	if n := mgr.KillElevated(); n != 0 {
		t.Fatalf("expected 0 elevated sessions, got %d", n)
	}
}
