package security

import (
	"slices"
	"strings"
	"sync/atomic"
)

const RedactedPlaceholder = "[REDACTED]"

type secretNeedle struct {
	val       string
	anchorIdx int
	anchor    byte
}

type redactorState struct {
	secrets  []secretNeedle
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
	needles := make([]secretNeedle, len(cleaned))
	for i, s := range cleaned {
		idx := pickRareByteIndex(s)
		needles[i] = secretNeedle{val: s, anchorIdx: idx, anchor: s[idx]}
	}
	st := &redactorState{secrets: needles}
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
// Lock-free atomic read + rarest-byte SIMD IndexByte pre-filter with zero allocations on clean strings.
func (r *Redactor) Scrub(input string) string {
	if r == nil || input == "" {
		return input
	}
	st := r.state.Load()
	if st == nil || len(st.secrets) == 0 || len(input) < st.minLen {
		return input
	}
	if len(st.secrets) == 1 {
		return replaceSingleNeedle(input, st.secrets[0])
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

func scanSecrets(input string, needles []secretNeedle) (matches, singleIdx, firstHit int) {
	firstHit = len(input)
	for i := range needles {
		idx := indexNeedle(input, needles[i])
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

func indexNeedle(input string, nd secretNeedle) int {
	nLen := len(nd.val)
	if len(input) < nLen {
		return -1
	}
	pos := nd.anchorIdx
	maxPos := len(input) - nLen + nd.anchorIdx
	for pos <= maxPos {
		rel := strings.IndexByte(input[pos:], nd.anchor)
		if rel < 0 {
			return -1
		}
		start := pos + rel - nd.anchorIdx
		if start+nLen <= len(input) && input[start:start+nLen] == nd.val {
			return start
		}
		pos += rel + 1
	}
	return -1
}

func replaceSingleNeedle(input string, nd secretNeedle) string {
	idx := indexNeedle(input, nd)
	if idx < 0 {
		return input
	}
	return replaceSingleFrom(input, nd, idx)
}

func replaceSingleFrom(input string, nd secretNeedle, first int) string {
	var sb strings.Builder
	sb.Grow(len(input))
	pos := 0
	idx := first
	for {
		sb.WriteString(input[pos:idx])
		sb.WriteString(RedactedPlaceholder)
		pos = idx + len(nd.val)
		next := indexNeedle(input[pos:], nd)
		if next < 0 {
			break
		}
		idx = pos + next
	}
	sb.WriteString(input[pos:])
	return sb.String()
}

var rarityTable = buildRarityTable()

func buildRarityTable() [256]uint8 {
	var t [256]uint8
	for i := range t {
		t[i] = 6
	}
	for c := byte('a'); c <= 'z'; c++ {
		t[c] = 8
	}
	for _, c := range []byte("qxzjvkwy") {
		t[c] = 5
	}
	for c := byte('0'); c <= '9'; c++ {
		t[c] = 4
	}
	for _, c := range []byte("-_+|") {
		t[c] = 3
	}
	for c := byte('A'); c <= 'Z'; c++ {
		t[c] = 2
	}
	for _, c := range []byte("=$@!~^%#") {
		t[c] = 1
	}
	return t
}

// pickRareByteIndex selects the byte least likely to appear in prose/code/JSON logs
// so SIMD strings.IndexByte skips cleanly across clean inputs with minimal false positives.
func pickRareByteIndex(s string) int {
	bestIdx := 0
	bestScore := rarityTable[s[0]]
	for i := 1; i < len(s); i++ {
		if sc := rarityTable[s[i]]; sc < bestScore {
			bestScore = sc
			bestIdx = i
			if bestScore == 1 {
				return bestIdx
			}
		}
	}
	return bestIdx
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
