package config

import (
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkConfigResolvePathAndDump(b *testing.B) {
	home := b.TempDir()
	proj := b.TempDir()
	sub := filepath.Join(proj, "internal", "pkg")
	_ = os.MkdirAll(sub, 0o755)
	_ = os.WriteFile(filepath.Join(sub, "file.go"), []byte("package pkg\n"), 0o600)

	jail := true
	st, err := Load(LoadOptions{DataDir: home, ProjectDir: proj, TokenOverride: "tok", FolderJail: &jail})
	if err != nil {
		b.Fatal(err)
	}

	b.Run("ResolvePath", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := st.ResolvePath("internal/pkg/file.go"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ParseINI", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := parseINI(DefaultConfigINITemplate); err != nil {
				b.Fatal(err)
			}
		}
	})
}
