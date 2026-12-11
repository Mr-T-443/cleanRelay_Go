package execx

import (
	"strings"
	"testing"
)

func FuzzShellQuote(f *testing.F) {
	f.Add("simple")
	f.Add("it's a 'test' $(rm -rf /) `id`")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		q := ShellQuote(s)
		if len(q) < 2 || q[0] != '\'' || q[len(q)-1] != '\'' {
			t.Fatalf("invalid quotes for %q -> %q", s, q)
		}
		// Unquoting '\'' back to ' must recover exact original string.
		inner := strings.ReplaceAll(q[1:len(q)-1], `'\''`, "'")
		if inner != s {
			t.Fatalf("roundtrip mismatch: got %q want %q", inner, s)
		}
	})
}
