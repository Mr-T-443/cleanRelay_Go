package security

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRedactorScrubsLongestFirstAndUpdates(t *testing.T) {
	r := NewRedactor("tok", "tok-super-secret", "cf-secret-123", "ab")
	if r.Count() != 3 {
		t.Fatalf("expected 3 active patterns (len < 3 ignored), got %d", r.Count())
	}
	got := r.Scrub("url=https://x/mcp/tok-super-secret cf=cf-secret-123 short=ab")
	if strings.Contains(got, "tok-super-secret") || strings.Contains(got, "cf-secret-123") {
		t.Fatalf("secret leaked: %q", got)
	}
	if !strings.Contains(got, "short=ab") {
		t.Fatalf("too-short literal should not be scrubbed: %q", got)
	}
	if strings.Count(got, RedactedPlaceholder) != 2 {
		t.Fatalf("expected exactly 2 redactions, got %q", got)
	}

	r.Update([]string{"new-rotated-token"})
	got2 := r.Scrub("old=tok-super-secret new=new-rotated-token")
	if strings.Contains(got2, "new-rotated-token") || !strings.Contains(got2, "tok-super-secret") {
		t.Fatalf("unexpected post-update scrub: %q", got2)
	}
}

func TestRedactorPropertyNeverLeaksRegisteredSecret(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		secret := rapid.StringMatching(`[A-Za-z0-9_-]{8,32}`).Draw(rt, "secret")
		prefix := rapid.StringMatching(`[a-z0-9 :/=]{0,20}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-z0-9 :/=]{0,20}`).Draw(rt, "suffix")
		r := NewRedactor(secret)
		out := r.Scrub(prefix + secret + suffix)
		if strings.Contains(out, secret) {
			rt.Fatalf("leaked secret %q in %q", secret, out)
		}
	})
}
