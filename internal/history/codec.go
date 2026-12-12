package history

import (
	"strconv"
	"unicode/utf8"
)

const (
	entryLenMask      uint32 = 0x3FFFFFFF
	entryFlagError    uint32 = 1 << 30
	entryFlagElevated uint32 = 1 << 31
)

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

func (e callIndexEntry) length() int32   { return int32(e.lenFlags & entryLenMask) }
func (e callIndexEntry) isError() bool   { return e.lenFlags&entryFlagError != 0 }
func (e callIndexEntry) elevated() bool  { return e.lenFlags&entryFlagElevated != 0 }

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

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b >= 0x20 && b < utf8.RuneSelf && b != '"' && b != '\\' {
			i++
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		var step int
		dst, step = appendJSONSpecial(dst, s, i, b)
		i += step
		start = i
	}
	if start < len(s) {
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
