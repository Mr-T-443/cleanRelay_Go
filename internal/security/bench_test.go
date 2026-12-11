package security

import (
	"strings"
	"testing"
)

func BenchmarkRedactorScrub(b *testing.B) {
	r := NewRedactor(
		"tok-a1b2c3d4e5f60718293a4b5c6d7e8f90",
		"cf-eyJhIjoiMTIzNDU2Nzg5MCIsInQiOiJhYmNkZWYifQ==",
		"ssh-pass-super-secret-value",
	)
	cleanText := strings.Repeat("normal log output line with no secrets at all 12345\n", 80)
	dirtyText := cleanText + "Authorization: Bearer tok-a1b2c3d4e5f60718293a4b5c6d7e8f90\n"

	b.Run("Clean4KB", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = r.Scrub(cleanText)
		}
	})
	b.Run("Dirty4KB", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = r.Scrub(dirtyText)
		}
	})
}
