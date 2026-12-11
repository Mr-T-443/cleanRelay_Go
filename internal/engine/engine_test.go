package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cleanrelay/internal/config"
	"cleanrelay/internal/history"
	"cleanrelay/internal/security"
)

func TestEngineAlphabeticalToolsNativeCallAndHistory(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("CLEANRELAY_DATA_DIR", home)
	st, err := config.Load(config.LoadOptions{DataDir: home, ProjectDir: proj, TokenOverride: "tok-secret-123"})
	if err != nil {
		t.Fatal(err)
	}
	red := security.NewRedactor(st.Secrets()...)
	hist, err := history.Open(home, st.Get().History, red.Scrub)
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()

	eng := New(st, red, hist)
	for _, name := range []string{"write", "read", "batch", "exec", "history"} {
		n := name
		eng.RegisterTool(ToolSpec{
			Name: n,
			Handler: func(_ context.Context, _ string, args json.RawMessage) ToolResult {
				return ToolResult{Output: "ran:" + n + " leak=tok-secret-123 args=" + string(args)}
			},
		})
	}

	tools := eng.ListTools()
	wantOrder := []string{"batch", "exec", "history", "read", "write"}
	for i, w := range wantOrder {
		if tools[i].Name != w {
			t.Fatalf("tools[%d]=%q want %q", i, tools[i].Name, w)
		}
	}

	res := eng.CallTool(context.Background(), "cli-1", "read", json.RawMessage(`{"target":"openwrt","path":"/etc/config/network"}`))
	if res.IsError || strings.Contains(res.Output, "tok-secret-123") {
		t.Fatalf("unexpected tool result: %+v", res)
	}
	recent, err := hist.Recent("cli-1", "read", "openwrt", 10)
	if err != nil || len(recent) != 1 {
		t.Fatalf("expected 1 persisted history entry, got %+v err=%v", recent, err)
	}
}
