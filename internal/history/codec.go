package history

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	entryLenMask      uint32 = 0x3FFFFFFF
	entryFlagError    uint32 = 1 << 30
	entryFlagElevated uint32 = 1 << 31
)

var jsonSafeByte = buildJSONSafeTable()

func buildJSONSafeTable() [256]bool {
	var t [256]bool
	for i := 0x20; i < utf8.RuneSelf; i++ {
		if i != '"' && i != '\\' {
			t[i] = true
		}
	}
	return t
}

// callIndexEntry is a 32-byte, pointer-free (noscan) in-memory index record.
// Keeping zero heap pointers eliminates GC scan overhead across tens of thousands of entries.
type callIndexEntry struct {
	id       int64
	offset   int64
	lenFlags uint32
	segID    int32
	sessID   uint32
	toolID   uint16
	tgtID    uint16
}

func makeCallIndexEntry(id, offset int64, length int32, segID int32, sessID uint32, toolID, tgtID uint16, isErr, elev bool) callIndexEntry {
	lf := uint32(length) & entryLenMask
	if isErr {
		lf |= entryFlagError
	}
	if elev {
		lf |= entryFlagElevated
	}
	return callIndexEntry{
		id:       id,
		offset:   offset,
		lenFlags: lf,
		segID:    segID,
		sessID:   sessID,
		toolID:   toolID,
		tgtID:    tgtID,
	}
}

func (e callIndexEntry) length() int32  { return int32(e.lenFlags & entryLenMask) }
func (e callIndexEntry) isError() bool  { return e.lenFlags&entryFlagError != 0 }
func (e callIndexEntry) elevated() bool { return e.lenFlags&entryFlagElevated != 0 }

type strIntern32 struct {
	m    map[string]uint32
	next uint32
}

func newStrIntern32() strIntern32 {
	return strIntern32{m: make(map[string]uint32, 16)}
}

func (si *strIntern32) intern(s string) uint32 {
	if s == "" {
		return 0
	}
	if id, ok := si.m[s]; ok {
		return id
	}
	si.next++
	si.m[s] = si.next
	return si.next
}

func (si *strIntern32) internBytes(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	if id, ok := si.m[string(b)]; ok {
		return id
	}
	si.next++
	si.m[string(b)] = si.next
	return si.next
}

func (si *strIntern32) lookup(s string) (uint32, bool) {
	if s == "" {
		return 0, true
	}
	id, ok := si.m[s]
	return id, ok
}

type strIntern16 struct {
	m    map[string]uint16
	next uint16
}

func newStrIntern16() strIntern16 {
	return strIntern16{m: make(map[string]uint16, 16)}
}

func (si *strIntern16) intern(s string) uint16 {
	if s == "" {
		return 0
	}
	if id, ok := si.m[s]; ok {
		return id
	}
	if si.next == 0xFFFF {
		return 0xFFFF
	}
	si.next++
	si.m[s] = si.next
	return si.next
}

func (si *strIntern16) internBytes(b []byte) uint16 {
	if len(b) == 0 {
		return 0
	}
	if id, ok := si.m[string(b)]; ok {
		return id
	}
	if si.next == 0xFFFF {
		return 0xFFFF
	}
	si.next++
	si.m[string(b)] = si.next
	return si.next
}

func (si *strIntern16) lookup(s string) (uint16, bool) {
	if s == "" {
		return 0, true
	}
	id, ok := si.m[s]
	return id, ok
}

// appendEntryRecordJSON encodes an EntryRecord as compact single-line JSON + '\n'
// without reflection or HTML escaping (matching json.Encoder with SetEscapeHTML(false)).
func appendEntryRecordJSON(dst []byte, rec EntryRecord) []byte {
	dst = append(dst, `{"id":`...)
	dst = strconv.AppendInt(dst, rec.ID, 10)
	dst = appendJSONFieldString(dst, `,"session_id":`, rec.SessionID)
	dst = appendJSONFieldString(dst, `,"timestamp_utc":`, rec.TimestampUTC)
	dst = appendJSONFieldString(dst, `,"tool_name":`, rec.ToolName)
	dst = appendJSONFieldString(dst, `,"target":`, rec.Target)
	dst = appendJSONFieldString(dst, `,"arguments_json":`, rec.ArgumentsJSON)
	dst = appendJSONFieldString(dst, `,"output_text":`, rec.OutputText)
	dst = append(dst, `,"is_error":`...)
	dst = strconv.AppendBool(dst, rec.IsError)
	dst = append(dst, `,"duration_ms":`...)
	dst = strconv.AppendInt(dst, rec.DurationMs, 10)
	dst = append(dst, `,"elevated":`...)
	dst = strconv.AppendBool(dst, rec.Elevated)
	dst = appendOptionalEntryFields(dst, rec)
	return append(dst, "}\n"...)
}

func appendOptionalEntryFields(dst []byte, rec EntryRecord) []byte {
	if rec.Status != "" {
		dst = appendJSONFieldString(dst, `,"status":`, rec.Status)
	}
	if rec.Decision != "" {
		dst = appendJSONFieldString(dst, `,"decision":`, rec.Decision)
	}
	if rec.ErrorCode != "" {
		dst = appendJSONFieldString(dst, `,"error_code":`, rec.ErrorCode)
	}
	if rec.WorkingDir != "" {
		dst = appendJSONFieldString(dst, `,"working_dir":`, rec.WorkingDir)
	}
	if rec.CacheHit {
		dst = append(dst, `,"cache_hit":true`...)
	}
	return dst
}

func appendJSONFieldString(dst []byte, prefix, val string) []byte {
	dst = append(dst, prefix...)
	return appendJSONString(dst, val)
}

const hexDigits = "0123456789abcdef"

func scanSafeJSONRun(s string, i int) int {
	n := len(s)
	for i+4 <= n && jsonSafeByte[s[i]] && jsonSafeByte[s[i+1]] && jsonSafeByte[s[i+2]] && jsonSafeByte[s[i+3]] {
		i += 4
	}
	for i < n && jsonSafeByte[s[i]] {
		i++
	}
	return i
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	n := len(s)
	for i := 0; i < n; {
		i = scanSafeJSONRun(s, i)
		if i >= n {
			break
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		var step int
		dst, step = appendJSONSpecial(dst, s, i, s[i])
		i += step
		start = i
	}
	if start < n {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func appendJSONSpecial(dst []byte, s string, i int, b byte) ([]byte, int) {
	if b < utf8.RuneSelf {
		return appendJSONEscapeByte(dst, b), 1
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	if r == utf8.RuneError && size == 1 {
		return append(dst, `\ufffd`...), 1
	}
	if r == '\u2028' || r == '\u2029' {
		return append(dst, '\\', 'u', '2', '0', '2', hexDigits[r&0xF]), size
	}
	return append(dst, s[i:i+size]...), size
}

func appendJSONEscapeByte(dst []byte, b byte) []byte {
	switch b {
	case '"':
		return append(dst, `\"`...)
	case '\\':
		return append(dst, `\\`...)
	case '\b':
		return append(dst, `\b`...)
	case '\f':
		return append(dst, `\f`...)
	case '\n':
		return append(dst, `\n`...)
	case '\r':
		return append(dst, `\r`...)
	case '\t':
		return append(dst, `\t`...)
	default:
		return append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
	}
}

// unmarshalEntryRecord decodes a JSONL EntryRecord without reflection or encoding/json overhead.
// Falls back to stdlib json.Unmarshal on any non-standard escapes (e.g. \uXXXX) or unknown fields.
func unmarshalEntryRecord(raw []byte, dst *EntryRecord) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return json.Unmarshal(trimmed, dst)
	}
	var rec EntryRecord
	if parseEntryFast(trimmed[1:len(trimmed)-1], &rec) {
		*dst = rec
		return nil
	}
	*dst = EntryRecord{}
	return json.Unmarshal(trimmed, dst)
}

func parseEntryFast(body []byte, dst *EntryRecord) bool {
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
		next, ok = applyFastEntryField(key, body, next, dst)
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

func parseFastKey(b []byte, pos int) ([]byte, int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return nil, 0, false
	}
	start := pos + 1
	endRel := bytes.IndexByte(b[start:], '"')
	if endRel < 0 {
		return nil, 0, false
	}
	key := b[start : start+endRel]
	if bytes.IndexByte(key, '\\') >= 0 {
		return nil, 0, false
	}
	p := skipJSONWS(b, start+endRel+1)
	if p >= len(b) || b[p] != ':' {
		return nil, 0, false
	}
	return key, skipJSONWS(b, p+1), true
}

func applyFastEntryField(key, b []byte, pos int, dst *EntryRecord) (int, bool) {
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
	default:
		return applyFastEntryStringField(key, b, pos, dst)
	}
}

func applyFastEntryStringField(key, b []byte, pos int, dst *EntryRecord) (int, bool) {
	slot := selectEntryStringSlot(key, dst)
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

func selectEntryStringSlot(key []byte, dst *EntryRecord) *string {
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
	case "output_text":
		return &dst.OutputText
	default:
		return selectOptionalEntryStringSlot(key, dst)
	}
}

func selectOptionalEntryStringSlot(key []byte, dst *EntryRecord) *string {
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

func parseFastJSONString(b []byte, pos int) (string, int, bool) {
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
		if c, hit := internCommonJSONToken(raw); hit {
			return c, end + 1, true
		}
		return string(raw), end + 1, true
	}
	s, ok := unescapeSimpleJSONString(raw)
	return s, end + 1, ok
}

var commonJSONTokens = map[string]string{
	"local":         "local",
	"read":          "read",
	"write":         "write",
	"search":        "search",
	"manage":        "manage",
	"exec":          "exec",
	"batch":         "batch",
	"history":       "history",
	"ok":            "ok",
	"allowed":       "allowed",
	"approved":      "approved",
	"error":         "error",
	"auto-yolo":     "auto-yolo",
	"auto-read":     "auto-read",
	"auto-readonly": "auto-readonly",
	"default":       "default",
}

func internCommonJSONToken(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	if len(raw) > 13 {
		return "", false
	}
	v, ok := commonJSONTokens[string(raw)]
	return v, ok
}

func scanJSONStringEnd(b []byte, start int) (int, bool, bool) {
	hasEsc := false
	for i := start; i < len(b); {
		relQ := bytes.IndexByte(b[i:], '"')
		if relQ < 0 {
			return 0, false, false
		}
		q := i + relQ
		relBS := bytes.IndexByte(b[i:q], '\\')
		if relBS < 0 {
			if hasControlByte(b[i:q]) {
				return 0, false, false
			}
			return q, hasEsc, true
		}
		bs := i + relBS
		if hasControlByte(b[i:bs]) || bs+1 >= len(b) || b[bs+1] == 'u' {
			return 0, true, false
		}
		hasEsc = true
		i = bs + 2
	}
	return 0, false, false
}

const (
	swarLo20 uint64 = 0x2020202020202020
	swarHi80 uint64 = 0x8080808080808080
)

func hasControlByte(b []byte) bool {
	i := 0
	for i+8 <= len(b) {
		w := binary.LittleEndian.Uint64(b[i:])
		if ((w - swarLo20) &^ w & swarHi80) != 0 {
			return true
		}
		i += 8
	}
	for ; i < len(b); i++ {
		if b[i] < 0x20 {
			return true
		}
	}
	return false
}

func unescapeSimpleJSONString(raw []byte) (string, bool) {
	var sb strings.Builder
	sb.Grow(len(raw))
	for i := 0; i < len(raw); {
		rel := bytes.IndexByte(raw[i:], '\\')
		if rel < 0 {
			sb.Write(raw[i:])
			return sb.String(), true
		}
		if rel > 0 {
			sb.Write(raw[i : i+rel])
		}
		escPos := i + rel + 1
		if escPos >= len(raw) {
			return "", false
		}
		ch, ok := decodeSimpleEscape(raw[escPos])
		if !ok {
			return "", false
		}
		sb.WriteByte(ch)
		i = escPos + 1
	}
	return sb.String(), true
}

func decodeSimpleEscape(c byte) (byte, bool) {
	switch c {
	case '"', '\\', '/':
		return c, true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'b':
		return '\b', true
	case 'f':
		return '\f', true
	default:
		return 0, false
	}
}

func parseFastInt64(b []byte, pos int) (int64, int, bool) {
	if pos >= len(b) {
		return 0, 0, false
	}
	neg := false
	if b[pos] == '-' {
		neg = true
		pos++
	}
	start := pos
	var v int64
	for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
		v = v*10 + int64(b[pos]-'0')
		pos++
	}
	if pos == start {
		return 0, 0, false
	}
	if neg {
		v = -v
	}
	return v, pos, true
}

func parseFastBool(b []byte, pos int) (bool, int, bool) {
	if pos+4 <= len(b) && string(b[pos:pos+4]) == "true" {
		return true, pos + 4, true
	}
	if pos+5 <= len(b) && string(b[pos:pos+5]) == "false" {
		return false, pos + 5, true
	}
	return false, 0, false
}

func skipJSONWS(b []byte, pos int) int {
	for pos < len(b) && (b[pos] == ' ' || b[pos] == '\t' || b[pos] == '\r' || b[pos] == '\n') {
		pos++
	}
	return pos
}
