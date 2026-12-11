package fsops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
)

func BenchmarkFSReadCached(b *testing.B) {
	home := b.TempDir()
	proj := b.TempDir()
	b.Setenv("WEB2PC_HOME", home)
	p := filepath.Join(proj, "sample.txt")
	_ = os.WriteFile(p, []byte("line1\nline2\nline3\nline4\n"), 0o600)
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		b.Fatal(err)
	}
	svc := NewService(st, cache.New(8, nil))
	_, _, _ = svc.Read(context.Background(), ReadParams{Path: "sample.txt"})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := svc.Read(context.Background(), ReadParams{Path: "sample.txt"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFSSearchLiteral(b *testing.B) {
	st, err := config.Load(config.LoadOptions{
		DataDir:       b.TempDir(),
		ProjectDir:    "../..",
		TokenOverride: "tok",
	})
	if err != nil {
		b.Fatal(err)
	}
	c := cache.New(16, nil)
	_ = c.StartWatcher(st.ProjectRoot())
	defer c.StopWatcher()
	svc := NewService(st, c)
	// Warm tree once
	_, _, _ = svc.Search(context.Background(), SearchParams{Query: "WorkspaceCache", CaseSensitive: true})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := svc.Search(context.Background(), SearchParams{Query: "WorkspaceCache", CaseSensitive: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFSSearchCaseInsensitive(b *testing.B) {
	st, err := config.Load(config.LoadOptions{
		DataDir:       b.TempDir(),
		ProjectDir:    "../..",
		TokenOverride: "tok",
	})
	if err != nil {
		b.Fatal(err)
	}
	c := cache.New(16, nil)
	_ = c.StartWatcher(st.ProjectRoot())
	defer c.StopWatcher()
	svc := NewService(st, c)
	_, _, _ = svc.Search(context.Background(), SearchParams{Query: "workspacecache", CaseSensitive: false})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := svc.Search(context.Background(), SearchParams{Query: "workspacecache", CaseSensitive: false}); err != nil {
			b.Fatal(err)
		}
	}
}
