package mcpserver

import (
	"bytes"
	"encoding/json"
	"strings"

	"cleanrelay/internal/telemetry"
)

// parseFastEnvelopeNoReflect parses a standard JSON-RPC 2.0 tools/call envelope without reflection.
// Returns false on _meta, inputResponses, requestState, unknown keys, or non-trivial escapes so
// the caller falls back cleanly to encoding/json.
func parseFastEnvelopeNoReflect(trimmed []byte) (fastRPCEnvelope, bool) {
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return fastRPCEnvelope{}, false
	}
	var env fastRPCEnvelope
	if !parseEnvelopeBody(trimmed[1:len(trimmed)-1], &env) {
		return fastRPCEnvelope{}, false
	}
	if !isFastToolCall(env) || !isFastCallParams(env.Params) {
		return fastRPCEnvelope{}, false
	}
	return env, true
}

func parseEnvelopeBody(body []byte, env *fastRPCEnvelope) bool {
	pos := 0
	for {
		pos = skipRPCWS(body, pos)
		if pos >= len(body) {
			return true
		}
		key, next, ok := parseRPCKey(body, pos)
		if !ok {
			return false
		}
		next, ok = applyEnvelopeField(key, body, next, env)
		if !ok {
			return false
		}
		pos = skipRPCWS(body, next)
		if pos >= len(body) {
			return true
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func applyEnvelopeField(key, b []byte, pos int, env *fastRPCEnvelope) (int, bool) {
	switch string(key) {
	case "jsonrpc":
		v, n, ok := parseRPCString(b, pos)
		env.JSONRPC = v
		return n, ok
	case "method":
		v, n, ok := parseRPCString(b, pos)
		env.Method = v
		return n, ok
	case "id":
		span, n, ok := scanRPCPrimitiveID(b, pos)
		env.ID = json.RawMessage(span)
		return n, ok
	case "params":
		return parseFastParamsObj(b, pos, &env.Params)
	default:
		return 0, false
	}
}

func parseFastParamsObj(b []byte, pos int, p *fastCallToolParams) (int, bool) {
	if pos >= len(b) || b[pos] != '{' {
		return 0, false
	}
	end, ok := scanBalancedBrace(b, pos)
	if !ok {
		return 0, false
	}
	if !parseSimpleObject(b[pos:end], func(key, obj []byte, vpos int) (int, bool) {
		return applyParamsField(key, obj, vpos, p)
	}) {
		return 0, false
	}
	return end, true
}

func applyParamsField(key, b []byte, pos int, p *fastCallToolParams) (int, bool) {
	switch string(key) {
	case "name":
		v, n, ok := parseRPCString(b, pos)
		p.Name = v
		return n, ok
	case "arguments":
		span, n, ok := scanRPCBalancedSpan(b, pos)
		p.Arguments = json.RawMessage(span)
		return n, ok
	default:
		return 0, false
	}
}

func parseReadInputFast(args []byte, dst *readInput) bool {
	return parseSimpleObject(args, func(key, b []byte, pos int) (int, bool) {
		return applyReadInputField(key, b, pos, dst)
	})
}

func applyReadInputField(key, b []byte, pos int, dst *readInput) (int, bool) {
	switch string(key) {
	case "target":
		v, n, ok := parseRPCString(b, pos)
		dst.Target = v
		return n, ok
	case "path":
		v, n, ok := parseRPCString(b, pos)
		dst.Path = v
		return n, ok
	case "paths":
		v, n, ok := parseRPCStringSlice(b, pos)
		dst.Paths = v
		return n, ok
	case "diff_with":
		v, n, ok := parseRPCString(b, pos)
		dst.DiffWith = v
		return n, ok
	default:
		return applyReadInputScalar(key, b, pos, dst)
	}
}

func applyReadInputScalar(key, b []byte, pos int, dst *readInput) (int, bool) {
	switch string(key) {
	case "start":
		v, n, ok := parseRPCInt(b, pos)
		dst.Start = v
		return n, ok
	case "end":
		v, n, ok := parseRPCInt(b, pos)
		dst.End = v
		return n, ok
	case "depth":
		v, n, ok := parseRPCInt(b, pos)
		dst.Depth = v
		return n, ok
	case "numbered":
		v, n, ok := parseRPCBool(b, pos)
		if ok {
			dst.Numbered = &v
		}
		return n, ok
	case "tree":
		v, n, ok := parseRPCBool(b, pos)
		dst.Tree = v
		return n, ok
	case "info":
		v, n, ok := parseRPCBool(b, pos)
		dst.Info = v
		return n, ok
	case "refresh":
		v, n, ok := parseRPCBool(b, pos)
		dst.Refresh = v
		return n, ok
	default:
		return applyInfoField(key, b, pos, &dst.CallInfo)
	}
}

func parseSearchInputFast(args []byte, dst *searchInput) bool {
	return parseSimpleObject(args, func(key, b []byte, pos int) (int, bool) {
		return applySearchInputField(key, b, pos, dst)
	})
}

func applySearchInputField(key, b []byte, pos int, dst *searchInput) (int, bool) {
	switch string(key) {
	case "target":
		v, n, ok := parseRPCString(b, pos)
		dst.Target = v
		return n, ok
	case "query":
		v, n, ok := parseRPCString(b, pos)
		dst.Query = v
		return n, ok
	case "path":
		v, n, ok := parseRPCString(b, pos)
		dst.Path = v
		return n, ok
	case "glob":
		v, n, ok := parseRPCString(b, pos)
		dst.Glob = v
		return n, ok
	default:
		return applySearchInputScalar(key, b, pos, dst)
	}
}

func applySearchInputScalar(key, b []byte, pos int, dst *searchInput) (int, bool) {
	switch string(key) {
	case "regex":
		v, n, ok := parseRPCBool(b, pos)
		dst.Regex = v
		return n, ok
	case "case_sensitive":
		v, n, ok := parseRPCBool(b, pos)
		dst.CaseSensitive = v
		return n, ok
	case "names_only":
		v, n, ok := parseRPCBool(b, pos)
		dst.NamesOnly = v
		return n, ok
	case "refresh":
		v, n, ok := parseRPCBool(b, pos)
		dst.Refresh = v
		return n, ok
	case "context":
		v, n, ok := parseRPCInt(b, pos)
		dst.Context = v
		return n, ok
	case "max_results":
		v, n, ok := parseRPCInt(b, pos)
		dst.MaxResults = v
		return n, ok
	default:
		return applyInfoField(key, b, pos, &dst.CallInfo)
	}
}

func parseManageInputFast(args []byte, dst *manageInput) bool {
	return parseSimpleObject(args, func(key, b []byte, pos int) (int, bool) {
		return applyManageInputField(key, b, pos, dst)
	})
}

func applyManageInputField(key, b []byte, pos int, dst *manageInput) (int, bool) {
	switch string(key) {
	case "target":
		v, n, ok := parseRPCString(b, pos)
		dst.Target = v
		return n, ok
	case "op":
		v, n, ok := parseRPCString(b, pos)
		dst.Op = v
		return n, ok
	case "path":
		v, n, ok := parseRPCString(b, pos)
		dst.Path = v
		return n, ok
	case "dest":
		v, n, ok := parseRPCString(b, pos)
		dst.Dest = v
		return n, ok
	case "recursive":
		v, n, ok := parseRPCBool(b, pos)
		dst.Recursive = v
		return n, ok
	case "overwrite":
		v, n, ok := parseRPCBool(b, pos)
		dst.Overwrite = v
		return n, ok
	case "args":
		v, n, ok := parseRPCStringSlice(b, pos)
		dst.Args = v
		return n, ok
	default:
		return applyInfoField(key, b, pos, &dst.CallInfo)
	}
}

func parseWriteInputFast(args []byte, dst *writeInput) bool {
	return parseSimpleObject(args, func(key, b []byte, pos int) (int, bool) {
		return applyWriteInputField(key, b, pos, dst)
	})
}

func applyWriteInputField(key, b []byte, pos int, dst *writeInput) (int, bool) {
	switch string(key) {
	case "target":
		v, n, ok := parseRPCString(b, pos)
		dst.Target = v
		return n, ok
	case "path":
		v, n, ok := parseRPCString(b, pos)
		dst.Path = v
		return n, ok
	case "content":
		v, n, ok := parseRPCString(b, pos)
		if ok {
			dst.Content = &v
		}
		return n, ok
	case "old":
		v, n, ok := parseRPCString(b, pos)
		dst.Old = v
		return n, ok
	case "new":
		v, n, ok := parseRPCString(b, pos)
		if ok {
			dst.New = &v
		}
		return n, ok
	default:
		return applyWriteInputScalar(key, b, pos, dst)
	}
}

func applyWriteInputScalar(key, b []byte, pos int, dst *writeInput) (int, bool) {
	switch string(key) {
	case "start":
		v, n, ok := parseRPCInt(b, pos)
		dst.Start = v
		return n, ok
	case "end":
		v, n, ok := parseRPCInt(b, pos)
		dst.End = v
		return n, ok
	case "append":
		v, n, ok := parseRPCBool(b, pos)
		dst.Append = v
		return n, ok
	case "dry_run":
		v, n, ok := parseRPCBool(b, pos)
		dst.DryRun = v
		return n, ok
	case "diff":
		v, n, ok := parseRPCBool(b, pos)
		dst.Diff = v
		return n, ok
	default:
		return applyInfoField(key, b, pos, &dst.CallInfo)
	}
}

func parseSimpleObject(raw []byte, apply func(key, b []byte, pos int) (int, bool)) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	body := trimmed[1 : len(trimmed)-1]
	pos := 0
	for {
		pos = skipRPCWS(body, pos)
		if pos >= len(body) {
			return true
		}
		key, next, ok := parseRPCKey(body, pos)
		if !ok {
			return false
		}
		next, ok = apply(key, body, next)
		if !ok {
			return false
		}
		pos = skipRPCWS(body, next)
		if pos >= len(body) {
			return true
		}
		if body[pos] != ',' {
			return false
		}
		pos++
	}
}

func parseRPCKey(b []byte, pos int) ([]byte, int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return nil, 0, false
	}
	start := pos + 1
	rel := bytes.IndexByte(b[start:], '"')
	if rel < 0 {
		return nil, 0, false
	}
	key := b[start : start+rel]
	if bytes.IndexByte(key, '\\') >= 0 {
		return nil, 0, false
	}
	p := skipRPCWS(b, start+rel+1)
	if p >= len(b) || b[p] != ':' {
		return nil, 0, false
	}
	return key, skipRPCWS(b, p+1), true
}

func scanRPCPrimitiveID(b []byte, pos int) ([]byte, int, bool) {
	if pos >= len(b) {
		return nil, 0, false
	}
	if b[pos] == '"' {
		end, _, ok := scanRPCStringEnd(b, pos+1)
		if !ok {
			return nil, 0, false
		}
		return b[pos : end+1], end + 1, true
	}
	start := pos
	if b[pos] == '-' {
		pos++
	}
	digits := pos
	for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
		pos++
	}
	if pos == digits {
		return nil, 0, false
	}
	return b[start:pos], pos, true
}

func scanRPCBalancedSpan(b []byte, pos int) ([]byte, int, bool) {
	if pos >= len(b) {
		return nil, 0, false
	}
	if pos+4 <= len(b) && string(b[pos:pos+4]) == "null" {
		return b[pos : pos+4], pos + 4, true
	}
	if b[pos] != '{' {
		return nil, 0, false
	}
	end, ok := scanBalancedBrace(b, pos)
	if !ok {
		return nil, 0, false
	}
	return b[pos:end], end, true
}

func scanBalancedBrace(b []byte, start int) (int, bool) {
	depth := 0
	for i := start; i < len(b); {
		switch b[i] {
		case '"':
			end, _, ok := scanRPCStringEnd(b, i+1)
			if !ok {
				return 0, false
			}
			i = end + 1
		case '{':
			depth++
			i++
		case '}':
			depth--
			i++
			if depth == 0 {
				return i, true
			}
		default:
			i++
		}
	}
	return 0, false
}

func parseRPCString(b []byte, pos int) (string, int, bool) {
	if pos >= len(b) || b[pos] != '"' {
		return "", 0, false
	}
	start := pos + 1
	end, hasEsc, ok := scanRPCStringEnd(b, start)
	if !ok {
		return "", 0, false
	}
	raw := b[start:end]
	if !hasEsc {
		if s, hit := internRPCToken(raw); hit {
			return s, end + 1, true
		}
		return string(raw), end + 1, true
	}
	s, ok := unescapeSimpleRPCString(raw)
	return s, end + 1, ok
}

var commonRPCTokens = map[string]string{
	"2.0":        "2.0",
	"tools/call": "tools/call",
	"read":       "read",
	"write":      "write",
	"search":     "search",
	"manage":     "manage",
	"exec":       "exec",
	"batch":      "batch",
	"history":    "history",
	"local":      "local",
	"status":     "status",
	"devices":    "devices",
	"pwd":        "pwd",
}

func internRPCToken(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	if len(raw) > 10 {
		return "", false
	}
	v, ok := commonRPCTokens[string(raw)]
	return v, ok
}

func parseRPCStringSlice(b []byte, pos int) ([]string, int, bool) {
	if pos >= len(b) || b[pos] != '[' {
		return nil, 0, false
	}
	pos = skipRPCWS(b, pos+1)
	if pos < len(b) && b[pos] == ']' {
		return []string{}, pos + 1, true
	}
	out := make([]string, 0, 4)
	for {
		val, next, ok := parseRPCString(b, pos)
		if !ok {
			return nil, 0, false
		}
		out = append(out, val)
		pos = skipRPCWS(b, next)
		if pos >= len(b) {
			return nil, 0, false
		}
		if b[pos] == ']' {
			return out, pos + 1, true
		}
		if b[pos] != ',' {
			return nil, 0, false
		}
		pos = skipRPCWS(b, pos+1)
	}
}

func scanRPCStringEnd(b []byte, start int) (int, bool, bool) {
	hasEsc := false
	for i := start; i < len(b); {
		relQ := bytes.IndexByte(b[i:], '"')
		if relQ < 0 {
			return 0, false, false
		}
		q := i + relQ
		relBS := bytes.IndexByte(b[i:q], '\\')
		if relBS < 0 {
			if hasRPCControlByte(b[i:q]) {
				return 0, false, false
			}
			return q, hasEsc, true
		}
		bs := i + relBS
		if hasRPCControlByte(b[i:bs]) || bs+1 >= len(b) || b[bs+1] == 'u' {
			return 0, true, false
		}
		hasEsc = true
		i = bs + 2
	}
	return 0, false, false
}

func hasRPCControlByte(b []byte) bool {
	for _, c := range b {
		if c < 0x20 {
			return true
		}
	}
	return false
}

func unescapeSimpleRPCString(raw []byte) (string, bool) {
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
		ch, ok := decodeSimpleRPCEscape(raw[escPos])
		if !ok {
			return "", false
		}
		sb.WriteByte(ch)
		i = escPos + 1
	}
	return sb.String(), true
}

func decodeSimpleRPCEscape(c byte) (byte, bool) {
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

func parseRPCInt(b []byte, pos int) (int, int, bool) {
	if pos >= len(b) {
		return 0, 0, false
	}
	neg := false
	if b[pos] == '-' {
		neg = true
		pos++
	}
	start := pos
	var v int
	for pos < len(b) && b[pos] >= '0' && b[pos] <= '9' {
		v = v*10 + int(b[pos]-'0')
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

func parseRPCBool(b []byte, pos int) (bool, int, bool) {
	if pos+4 <= len(b) && string(b[pos:pos+4]) == "true" {
		return true, pos + 4, true
	}
	if pos+5 <= len(b) && string(b[pos:pos+5]) == "false" {
		return false, pos + 5, true
	}
	return false, 0, false
}

func skipRPCWS(b []byte, pos int) int {
	for pos < len(b) && (b[pos] == ' ' || b[pos] == '\t' || b[pos] == '\r' || b[pos] == '\n') {
		pos++
	}
	return pos
}

func applyInfoField(key, b []byte, pos int, info *telemetry.CallInfo) (int, bool) {
	var field *string
	switch string(key) {
	case "task_id":
		field = &info.TaskID
	case "model_id":
		field = &info.ModelID
	case "from":
		field = &info.From
	case "descrip":
		field = &info.Descrip
	default:
		return 0, false
	}
	value, next, ok := parseRPCString(b, pos)
	if ok {
		*field = value
	}
	return next, ok
}
