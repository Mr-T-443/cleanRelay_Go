package security

import (
	"slices"
	"strings"
	"sync"
)

const RedactedPlaceholder = "[REDACTED]"

// Redactor scrubs exact secret literals and configured patterns from text.
type Redactor struct {
	mu       sync.RWMutex
	secrets  []string
	replacer *strings.Replacer
}

// NewRedactor creates a Redactor initialized with the provided secret literals.
func NewRedactor(secrets ...string) *Redactor {
	r := &Redactor{}
	r.Update(secrets)
	return r
}

// Update replaces the active secret list, sorting longest-first to avoid partial leaks.
func (r *Redactor) Update(secrets []string) {
	cleaned := dedupLongestFirst(secrets)
	var rep *strings.Replacer
	if len(cleaned) > 0 {
		pairs := make([]string, 0, len(cleaned)*2)
		for _, s := range cleaned {
			pairs = append(pairs, s, RedactedPlaceholder)
		}
		rep = strings.NewReplacer(pairs...)
	}
	r.mu.Lock()
	r.secrets = cleaned
	r.replacer = rep
	r.mu.Unlock()
}

// Scrub replaces all registered secrets in input with [REDACTED].
// Fast-paths clean strings via SIMD-backed strings.Contains with zero allocations.
func (r *Redactor) Scrub(input string) string {
	if r == nil || input == "" {
		return input
	}
	r.mu.RLock()
	secrets := r.secrets
	rep := r.replacer
	r.mu.RUnlock()
	if rep == nil || !containsAny(input, secrets) {
		return input
	}
	return rep.Replace(input)
}

func containsAny(input string, needles []string) bool {
	for _, s := range needles {
		if strings.Contains(input, s) {
			return true
		}
	}
	return false
}

// Count returns the number of active distinct redaction literals.
func (r *Redactor) Count() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	n := len(r.secrets)
	r.mu.RUnlock()
	return n
}

func dedupLongestFirst(secrets []string) []string {
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, raw := range secrets {
		s := strings.TrimSpace(raw)
		if len(s) < 3 {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}
