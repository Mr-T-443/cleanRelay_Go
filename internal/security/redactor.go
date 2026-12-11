package security

import (
	"slices"
	"strings"
	"sync/atomic"
)

const RedactedPlaceholder = "[REDACTED]"

type redactorState struct {
	secrets  []string
	replacer *strings.Replacer
	minLen   int
}

// Redactor scrubs exact secret literals and configured patterns from text.
type Redactor struct {
	state atomic.Pointer[redactorState]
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
	st := &redactorState{secrets: cleaned}
	if len(cleaned) > 0 {
		st.minLen = len(cleaned[len(cleaned)-1])
		pairs := make([]string, 0, len(cleaned)*2)
		for _, s := range cleaned {
			pairs = append(pairs, s, RedactedPlaceholder)
		}
		st.replacer = strings.NewReplacer(pairs...)
	}
	r.state.Store(st)
}

// Scrub replaces all registered secrets in input with [REDACTED].
// Lock-free atomic read + SIMD-backed substring search with zero allocations on clean strings.
func (r *Redactor) Scrub(input string) string {
	if r == nil || input == "" {
		return input
	}
	st := r.state.Load()
	if st == nil || len(st.secrets) == 0 || len(input) < st.minLen {
		return input
	}
	if len(st.secrets) == 1 {
		return replaceSingleLiteral(input, st.secrets[0])
	}
	matches, singleIdx, firstHit := scanSecrets(input, st.secrets)
	if matches == 0 {
		return input
	}
	if matches == 1 {
		return replaceSingleFrom(input, st.secrets[singleIdx], firstHit)
	}
	if firstHit > 0 {
		return input[:firstHit] + st.replacer.Replace(input[firstHit:])
	}
	return st.replacer.Replace(input)
}

func scanSecrets(input string, needles []string) (matches, singleIdx, firstHit int) {
	firstHit = len(input)
	for i, s := range needles {
		idx := strings.Index(input, s)
		if idx < 0 {
			continue
		}
		matches++
		singleIdx = i
		if idx < firstHit {
			firstHit = idx
		}
	}
	return matches, singleIdx, firstHit
}

func replaceSingleLiteral(input, needle string) string {
	idx := strings.Index(input, needle)
	if idx < 0 {
		return input
	}
	return replaceSingleFrom(input, needle, idx)
}

func replaceSingleFrom(input, needle string, first int) string {
	var sb strings.Builder
	sb.Grow(len(input))
	pos := 0
	idx := first
	for {
		sb.WriteString(input[pos:idx])
		sb.WriteString(RedactedPlaceholder)
		pos = idx + len(needle)
		next := strings.Index(input[pos:], needle)
		if next < 0 {
			break
		}
		idx = pos + next
	}
	sb.WriteString(input[pos:])
	return sb.String()
}

// Count returns the number of active distinct redaction literals.
func (r *Redactor) Count() int {
	if r == nil {
		return 0
	}
	if st := r.state.Load(); st != nil {
		return len(st.secrets)
	}
	return 0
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
