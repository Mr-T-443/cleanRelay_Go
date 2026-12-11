package engine

import (
	"context"
	"encoding/json"
	"testing"

	"cleanrelay/internal/config"
	"cleanrelay/internal/security"
)

func BenchmarkEngineCallTool(b *testing.B) {
	home := b.TempDir()
	proj := b.TempDir()
	st, err := config.Load(config.LoadOptions{DataDir: home, ProjectDir: proj, TokenOverride: "tok-bench"})
	if err != nil {
		b.Fatal(err)
	}
	red := security.NewRedactor(st.Secrets()...)
	eng := New(st, red, nil)
	eng.RegisterTool(ToolSpec{
		Name: "read",
		Handler: func(_ context.Context, _ string, _ json.RawMessage) ToolResult {
			return ToolResult{Output: "ok"}
		},
	})
	args := json.RawMessage(`{"target":"local","path":"README.md"}`)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := eng.CallTool(ctx, "s1", "read", args)
		if res.IsError {
			b.Fatal(res.Output)
		}
	}
}
