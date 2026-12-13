package history

import (
	"bytes"
	"sync"
)

const (
	scratchArenaInitCap = 16 * 1024
	scratchArenaMaxCap  = 512 * 1024
)

// entryScratch holds zero-allocation decoded slices for a single JSONL EntryRecord.
// Slices point directly into the raw line (when unescaped) or into arena (when unescaped).
type entryScratch struct {
	id           int64
	durationMs   int64
	isError      bool
	elevated     bool
	cacheHit     bool
	sessionID    []byte
	timestampUTC []byte
	toolName     []byte
	target       []byte
	argsJSON     []byte
	outputText   []byte
	status       []byte
	decision     []byte
	errorCode    []byte
	workingDir   []byte
	arena        []byte
}

var entryScratchPool = sync.Pool{
	New: func() any {
		return &entryScratch{
			arena: make([]byte, 0, scratchArenaInitCap),
		}
	},
}

func getEntryScratch() *entryScratch {
	return entryScratchPool.Get().(*entryScratch)
}

func putEntryScratch(sc *entryScratch) {
	if sc == nil {
		return
	}
	arena := sc.arena
	*sc = entryScratch{}
	if cap(arena) <= scratchArenaMaxCap {
		sc.arena = arena[:0]
	}
	entryScratchPool.Put(sc)
}

func (sc *entryScratch) reset() {
	arena := sc.arena[:0]
	*sc = entryScratch{arena: arena}
}

func parseEntryScratch(raw []byte, sc *entryScratch) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	sc.reset()
	return parseEntryScratchBody(trimmed[1:len(trimmed)-1], sc)
}

func parseEntryScratchBody(body []byte, sc *entryScratch) bool {
	pos := 0
	for {
		pos = skipJSONWS(body, pos)
		if pos >= len(body) {
			return true
		}
		key, next, ok := parseFastKey(body, pos)
		if !ok {
			return false
		}
		next, ok = applyScratchEntryField(key, body, next, sc)
		if !ok {
			return false
		}
		pos = skipJSONWS(body, next)
		if pos >= len(body) {
			return true
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func applyScratchEntryField(key, b []byte, pos int, sc *entryScratch) (int, bool) {
	switch string(key) {
	case "id":
		v, n, ok := parseFastInt64(b, pos)
		sc.id = v
		return n, ok
	case "duration_ms":
		v, n, ok := parseFastInt64(b, pos)
		sc.durationMs = v
		return n, ok
	case "is_error":
		v, n, ok := parseFastBool(b, pos)
		sc.isError = v
		return n, ok
	case "elevated":
		v, n, ok := parseFastBool(b, pos)
		sc.elevated = v
		return n, ok
	case "cache_hit":
		v, n, ok := parseFastBool(b, pos)
		sc.cacheHit = v
		return n, ok
	default:
		return applyScratchStringField(key, b, pos, sc)
	}
}

func applyScratchStringField(key, b []byte, pos int, sc *entryScratch) (int, bool) {
	slot := selectScratchStringSlot(key, sc)
	if slot == nil {
		return 0, false
	}
	val, next, ok := parseScratchJSONString(b, pos, &sc.arena)
	if !ok {
		return 0, false
	}
	*slot = val
	return next, true
}

func selectScratchStringSlot(key []byte, sc *entryScratch) *[]byte {
	switch string(key) {
	case "session_id":
		return &sc.sessionID
	case "timestamp_utc":
		return &sc.timestampUTC
	case "tool_name":
		return &sc.toolName
	case "target":
		return &sc.target
	case "arguments_json":
		return &sc.argsJSON
	case "output_text":
		return &sc.outputText
	default:
		return selectOptionalScratchSlot(key, sc)
	}
}

func selectOptionalScratchSlot(key []byte, sc *entryScratch) *[]byte {
	switch string(key) {
	case "status":
		return &sc.status
	case "decision":
		return &sc.decision
	case "error_code":
		return &sc.errorCode
	case "working_dir":
		return &sc.workingDir
	default:
		return nil
	}
}

func parseScratchJSONString(b []byte, pos int, arena *[]byte) ([]byte, int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return nil, 0, false
	}
	start := pos + 1
	end, hasEsc, ok := scanJSONStringEnd(b, start)
	if !ok {
		return nil, 0, false
	}
	raw := b[start:end]
	if !hasEsc {
		return raw, end + 1, true
	}
	off := len(*arena)
	dst, ok := appendUnescapedSimpleJSON(*arena, raw)
	if !ok {
		return nil, 0, false
	}
	*arena = dst
	return dst[off:], end + 1, true
}

func appendUnescapedSimpleJSON(dst, raw []byte) ([]byte, bool) {
	for i := 0; i < len(raw); {
		rel := bytes.IndexByte(raw[i:], '\\')
		if rel < 0 {
			return append(dst, raw[i:]...), true
		}
		if rel > 0 {
			dst = append(dst, raw[i:i+rel]...)
		}
		escPos := i + rel + 1
		if escPos >= len(raw) {
			return dst, false
		}
		ch, ok := decodeSimpleEscape(raw[escPos])
		if !ok {
			return dst, false
		}
		dst = append(dst, ch)
		i = escPos + 1
	}
	return dst, true
}

func bytesToInternedString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if s, ok := internCommonJSONToken(b); ok {
		return s
	}
	return string(b)
}

// parseSummaryFast decodes an EntrySummary directly from raw JSONL without heap-allocating full OutputText.
// For output_text it extracts at most snippetMaxChars bytes (stopping early) into a stack buffer.
func parseSummaryFast(raw []byte, dst *EntrySummary) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	*dst = EntrySummary{}
	return parseSummaryBody(trimmed[1:len(trimmed)-1], dst)
}

func parseSummaryBody(body []byte, dst *EntrySummary) bool {
	pos := 0
	for {
		pos = skipJSONWS(body, pos)
		if pos >= len(body) {
			return true
		}
		key, next, ok := parseFastKey(body, pos)
		if !ok {
			return false
		}
		next, ok = applySummaryField(key, body, next, dst)
		if !ok {
			return false
		}
		pos = skipJSONWS(body, next)
		if pos >= len(body) {
			return true
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func applySummaryField(key, b []byte, pos int, dst *EntrySummary) (int, bool) {
	switch string(key) {
	case "id":
		v, n, ok := parseFastInt64(b, pos)
		dst.ID = v
		return n, ok
	case "duration_ms":
		v, n, ok := parseFastInt64(b, pos)
		dst.DurationMs = v
		return n, ok
	case "is_error":
		v, n, ok := parseFastBool(b, pos)
		dst.IsError = v
		return n, ok
	case "elevated":
		v, n, ok := parseFastBool(b, pos)
		dst.Elevated = v
		return n, ok
	case "cache_hit":
		v, n, ok := parseFastBool(b, pos)
		dst.CacheHit = v
		return n, ok
	case "output_text":
		v, n, ok := parseTruncatedSnippet(b, pos)
		dst.Snippet = v
		return n, ok
	default:
		return applySummaryStringField(key, b, pos, dst)
	}
}

func applySummaryStringField(key, b []byte, pos int, dst *EntrySummary) (int, bool) {
	slot := selectSummaryStringSlot(key, dst)
	if slot == nil {
		return 0, false
	}
	val, next, ok := parseFastJSONString(b, pos)
	if !ok {
		return 0, false
	}
	*slot = val
	return next, true
}

func selectSummaryStringSlot(key []byte, dst *EntrySummary) *string {
	switch string(key) {
	case "session_id":
		return &dst.SessionID
	case "timestamp_utc":
		return &dst.TimestampUTC
	case "tool_name":
		return &dst.ToolName
	case "target":
		return &dst.Target
	case "arguments_json":
		return &dst.ArgumentsJSON
	default:
		return selectOptionalSummarySlot(key, dst)
	}
}

func selectOptionalSummarySlot(key []byte, dst *EntrySummary) *string {
	switch string(key) {
	case "status":
		return &dst.Status
	case "decision":
		return &dst.Decision
	case "error_code":
		return &dst.ErrorCode
	case "working_dir":
		return &dst.WorkingDir
	default:
		return nil
	}
}

func parseTruncatedSnippet(b []byte, pos int) (string, int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return "", 0, false
	}
	start := pos + 1
	end, hasEsc, ok := scanJSONStringEnd(b, start)
	if !ok {
		return "", 0, false
	}
	raw := b[start:end]
	if !hasEsc {
		return truncateSnippetBytes(raw), end + 1, true
	}
	s, ok := unescapeTruncatedSnippet(raw)
	return s, end + 1, ok
}

func unescapeTruncatedSnippet(raw []byte) (string, bool) {
	var buf [snippetMaxChars + 3]byte
	n := 0
	i := 0
	for i < len(raw) && n < snippetMaxChars {
		rel := bytes.IndexByte(raw[i:], '\\')
		if rel < 0 {
			take := min(len(raw)-i, snippetMaxChars-n)
			n += copy(buf[n:], raw[i:i+take])
			i += take
			break
		}
		if rel > 0 {
			take := min(rel, snippetMaxChars-n)
			n += copy(buf[n:], raw[i:i+take])
			i += take
			if n >= snippetMaxChars {
				break
			}
		}
		escPos := i + 1
		if escPos >= len(raw) {
			return "", false
		}
		ch, ok := decodeSimpleEscape(raw[escPos])
		if !ok {
			return "", false
		}
		buf[n] = ch
		n++
		i = escPos + 1
	}
	if i < len(raw) {
		copy(buf[n:], "...")
		n += 3
	}
	return string(buf[:n]), true
}

// entryIndexMeta holds only the fields needed to build the in-memory startup index.
type entryIndexMeta struct {
	id           int64
	sessionID    []byte
	timestampUTC []byte
	toolName     []byte
	target       []byte
	isError      bool
	elevated     bool
}

// parseEntryIndexMeta extracts index metadata without unescaping output_text or arguments_json.
func parseEntryIndexMeta(raw []byte, meta *entryIndexMeta, arena *[]byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	*meta = entryIndexMeta{}
	*arena = (*arena)[:0]
	return parseIndexMetaBody(trimmed[1:len(trimmed)-1], meta, arena)
}

func parseIndexMetaBody(body []byte, meta *entryIndexMeta, arena *[]byte) bool {
	pos := 0
	for {
		pos = skipJSONWS(body, pos)
		if pos >= len(body) {
			return true
		}
		key, next, ok := parseFastKey(body, pos)
		if !ok {
			return false
		}
		next, ok = applyIndexMetaField(key, body, next, meta, arena)
		if !ok {
			return false
		}
		pos = skipJSONWS(body, next)
		if pos >= len(body) {
			return true
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func applyIndexMetaField(key, b []byte, pos int, meta *entryIndexMeta, arena *[]byte) (int, bool) {
	switch string(key) {
	case "id":
		v, n, ok := parseFastInt64(b, pos)
		meta.id = v
		return n, ok
	case "is_error":
		v, n, ok := parseFastBool(b, pos)
		meta.isError = v
		return n, ok
	case "elevated":
		v, n, ok := parseFastBool(b, pos)
		meta.elevated = v
		return n, ok
	case "session_id":
		v, n, ok := parseScratchJSONString(b, pos, arena)
		meta.sessionID = v
		return n, ok
	case "timestamp_utc":
		v, n, ok := parseScratchJSONString(b, pos, arena)
		meta.timestampUTC = v
		return n, ok
	case "tool_name":
		v, n, ok := parseScratchJSONString(b, pos, arena)
		meta.toolName = v
		return n, ok
	case "target":
		v, n, ok := parseScratchJSONString(b, pos, arena)
		meta.target = v
		return n, ok
	default:
		return skipIndexMetaField(key, b, pos)
	}
}

func skipIndexMetaField(key, b []byte, pos int) (int, bool) {
	switch string(key) {
	case "duration_ms":
		_, n, ok := parseFastInt64(b, pos)
		return n, ok
	case "cache_hit":
		_, n, ok := parseFastBool(b, pos)
		return n, ok
	case "output_text", "arguments_json", "status", "decision", "error_code", "working_dir":
		return skipFastJSONString(b, pos)
	default:
		return 0, false
	}
}

func skipFastJSONString(b []byte, pos int) (int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return 0, false
	}
	end, _, ok := scanJSONStringEnd(b, pos+1)
	if !ok {
		return 0, false
	}
	return end + 1, true
}

// validateExportableLine checks that a trimmed JSONL line is valid single-line JSON with id > 0
// so ExportJSONL can stream raw bytes directly without decoding or reflection re-encoding.
func validateExportableLine(trimmed []byte) bool {
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	if bytes.IndexByte(trimmed, '\n') >= 0 || bytes.IndexByte(trimmed, '\r') >= 0 {
		return false
	}
	return validateExportBody(trimmed[1 : len(trimmed)-1])
}

func validateExportBody(body []byte) bool {
	pos := 0
	hasPositiveID := false
	for {
		pos = skipJSONWS(body, pos)
		if pos >= len(body) {
			return hasPositiveID
		}
		key, next, ok := parseFastKey(body, pos)
		if !ok {
			return false
		}
		var posID bool
		next, posID, ok = validateExportField(key, body, next)
		if !ok {
			return false
		}
		if posID {
			hasPositiveID = true
		}
		pos = skipJSONWS(body, next)
		if pos >= len(body) {
			return hasPositiveID
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func validateExportField(key, b []byte, pos int) (int, bool, bool) {
	switch string(key) {
	case "id":
		v, n, ok := parseFastInt64(b, pos)
		return n, v > 0, ok
	case "duration_ms":
		_, n, ok := parseFastInt64(b, pos)
		return n, false, ok
	case "is_error", "elevated", "cache_hit":
		_, n, ok := parseFastBool(b, pos)
		return n, false, ok
	case "session_id", "timestamp_utc", "tool_name", "target",
		"arguments_json", "output_text", "status", "decision", "error_code", "working_dir":
		n, ok := skipFastJSONString(b, pos)
		return n, false, ok
	default:
		return 0, false, false
	}
}
