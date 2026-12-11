package execx

import (
	"strings"
	"testing"
)

func BenchmarkStripANSIAndShellQuote(b *testing.B) {
	plain := strings.Repeat("ok  \tcleanrelay/internal/config\t0.123s\n", 50)
	colored := strings.Repeat("\x1b[32mok\x1b[0m  \tcleanrelay/internal/config\t0.123s\n", 50)

	b.Run("StripANSIPlain", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = StripANSI(plain)
		}
	})
	b.Run("StripANSIColored", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = StripANSI(colored)
		}
	})
	b.Run("ShellQuote", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = ShellQuote("/etc/config/network 'wan' test")
		}
	})
}
