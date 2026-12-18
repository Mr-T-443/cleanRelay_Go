package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"cleanrelay/internal/history"
	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxFastRPCBodyBytes = 4 * 1024 * 1024

var (
	rpcBufPool = sync.Pool{
		New: func() any { return bytes.NewBuffer(make([]byte, 0, 4096)) },
	}
	hdrKeyContentType = http.CanonicalHeaderKey("Content-Type")
	hdrKeyAccept      = http.CanonicalHeaderKey("Accept")
	hdrJSONBytes      = []string{"application/json"}
)

type directCallMeta struct {
	remote     remoteMeta
	meta       map[string]any
	header     http.Header
	rawArgs    json.RawMessage
	fastRPC    bool
	textPrefix string
	info       telemetry.CallInfo
}

type fastRPCEnvelope struct {
	JSONRPC string             `json:"jsonrpc"`
	ID      json.RawMessage    `json:"id"`
	Method  string             `json:"method"`
	Params  fastCallToolParams `json:"params"`
}

type fastCallToolParams struct {
	Name           string          `json:"name"`
	Arguments      json.RawMessage `json:"arguments"`
	Meta           map[string]any  `json:"_meta"`
	InputResponses json.RawMessage `json:"inputResponses"`
	RequestState   string          `json:"requestState"`
}

type fastToolFn func(*Server, context.Context, remoteMeta, []byte) (*mcp.CallToolResult, bool, error)

var fastToolHandlers = map[string]fastToolFn{
	"read":    fastHandleRead,
	"write":   fastHandleWrite,
	"search":  fastHandleSearch,
	"manage":  fastHandleManage,
	"exec":    fastHandleExec,
	"batch":   fastHandleBatch,
	"history": fastHandleHistory,
}

// tryFastMCPPost serves stateless single JSON-RPC 2.0 tools/call requests directly using
// single-pass envelope decoding, pooled buffers, and zero-reflection JSON-RPC encoding.
// Returns false (with r.Body restored) on any non-fast method, batch array, invalid header,
// or parse/validation edge case so go-sdk handles it identically.
func (s *Server) tryFastMCPPost(w http.ResponseWriter, r *http.Request) bool {
	if !fastRPCHeadersOK(r) {
		return false
	}
	buf, ok := readBoundedFastBody(r)
	if !ok {
		return false
	}
	defer recycleRPCBuf(buf)

	env, ok := parseFastToolEnvelope(buf.Bytes())
	if !ok {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	handler, ok := fastToolHandlers[env.Params.Name]
	if !ok {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	meta := s.requestMeta(r, "streamable-http")
	dm := &directCallMeta{
		remote:  meta,
		meta:    env.Params.Meta,
		header:  r.Header,
		rawArgs: env.Params.Arguments,
		fastRPC: true,
	}
	ctx := context.WithValue(r.Context(), directMetaCtxKey, dm)
	res, handled, err := handler(s, ctx, meta, normalizeFastArgs(env.Params.Arguments))
	if !handled || err != nil {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	writeFastRPCResult(w, env.ID, dm, res)
	return true
}

func parseFastToolEnvelope(raw []byte) (fastRPCEnvelope, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return fastRPCEnvelope{}, false
	}
	if env, ok := parseFastEnvelopeNoReflect(trimmed); ok {
		return env, true
	}
	var env fastRPCEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return fastRPCEnvelope{}, false
	}
	if !isFastToolCall(env) || !isFastCallParams(env.Params) {
		return fastRPCEnvelope{}, false
	}
	return env, true
}

func fastHandleRead(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in readInput
	if !parseReadInputFast(args, &in) {
		in = readInput{}
		if json.Unmarshal(args, &in) != nil {
			return nil, false, nil
		}
	}
	s.recordFastToolSession(meta, "read")
	res, _, err := invoke(s, ctx, "read", in.CallInfo, in, s.handleRead)
	return res, true, err
}

func fastHandleWrite(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in writeInput
	if !parseWriteInputFast(args, &in) {
		in = writeInput{}
		if json.Unmarshal(args, &in) != nil {
			return nil, false, nil
		}
	}
	s.recordFastToolSession(meta, "write")
	res, _, err := invoke(s, ctx, "write", in.CallInfo, in, s.handleWrite)
	return res, true, err
}

func fastHandleSearch(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in searchInput
	if !parseSearchInputFast(args, &in) {
		in = searchInput{}
		if json.Unmarshal(args, &in) != nil {
			return nil, false, nil
		}
	}
	if in.Query == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "search")
	res, _, err := invoke(s, ctx, "search", in.CallInfo, in, s.handleSearch)
	return res, true, err
}

func fastHandleManage(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in manageInput
	if !parseManageInputFast(args, &in) {
		in = manageInput{}
		if json.Unmarshal(args, &in) != nil {
			return nil, false, nil
		}
	}
	if in.Op == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "manage")
	res, _, err := invoke(s, ctx, "manage", in.CallInfo, in, s.handleManage)
	return res, true, err
}

func fastHandleExec(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in execInput
	if json.Unmarshal(args, &in) != nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "exec")
	res, _, err := invoke(s, ctx, "exec", in.CallInfo, in, s.handleExec)
	return res, true, err
}

func fastHandleBatch(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in batchInput
	if json.Unmarshal(args, &in) != nil || in.Steps == nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "batch")
	res, _, err := invoke(s, ctx, "batch", in.CallInfo, in, s.handleBatch)
	return res, true, err
}

func fastHandleHistory(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in historyInput
	if json.Unmarshal(args, &in) != nil || in.Op == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "history")
	res, _, err := invoke(s, ctx, "history", in.CallInfo, in, s.handleHistory)
	return res, true, err
}

func fastRPCHeadersOK(r *http.Request) bool {
	ct := firstHeader(r.Header, hdrKeyContentType)
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = ct[:idx]
	}
	if !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		return false
	}
	return acceptHasJSONAndSSE(r.Header[hdrKeyAccept])
}

func acceptHasJSONAndSSE(vals []string) bool {
	var hasJSON, hasSSE bool
	for _, v := range vals {
		if strings.Contains(v, "application/json") || strings.Contains(v, "*/*") {
			hasJSON = true
		}
		if strings.Contains(v, "text/event-stream") || strings.Contains(v, "*/*") {
			hasSSE = true
		}
	}
	return hasJSON && hasSSE
}

func readBoundedFastBody(r *http.Request) (*bytes.Buffer, bool) {
	if r.Body == nil || r.ContentLength > maxFastRPCBodyBytes {
		return nil, false
	}
	buf := rpcBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if r.ContentLength > 0 {
		buf.Grow(int(r.ContentLength) + 1)
	}
	n, err := buf.ReadFrom(io.LimitReader(r.Body, maxFastRPCBodyBytes+1))
	if err != nil || n > maxFastRPCBodyBytes {
		data := bytes.Clone(buf.Bytes())
		recycleRPCBuf(buf)
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), r.Body))
		return nil, false
	}
	_ = r.Body.Close()
	return buf, true
}

func restoreRequestBody(r *http.Request, raw []byte) {
	r.Body = io.NopCloser(bytes.NewReader(raw))
}

func isFastToolCall(env fastRPCEnvelope) bool {
	if env.JSONRPC != "2.0" || env.Method != "tools/call" || len(env.ID) == 0 {
		return false
	}
	id := bytes.TrimSpace(env.ID)
	return len(id) > 0 && !bytes.Equal(id, []byte("null"))
}

func isFastCallParams(p fastCallToolParams) bool {
	return p.Name != "" && len(p.InputResponses) == 0 && p.RequestState == ""
}

func normalizeFastArgs(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []byte("{}")
	}
	return trimmed
}

func (s *Server) recordFastToolSession(meta remoteMeta, toolName string) {
	sid := meta.sessionKey
	if sid == "" {
		sid = meta.transport + ":" + meta.remote
	}
	firstSeen := s.touchSessionTimestamp(sid, time.Now())
	s.hub.RecordClientMeta(sid, meta.toClientUpdate("", "", "", "tools/call", toolName, nil))
	if firstSeen && s.history != nil {
		_ = s.history.UpsertSession(history.SessionRecord{
			SessionID: sid, Hostname: meta.remote, InitialCWD: s.store.ProjectRoot(),
		})
	}
	if s.hub.Enabled(telemetry.LevelDebug) {
		s.hub.LogCtx(telemetry.LevelDebug, "MCP", telemetry.LogContext{
			SessionID:  sid,
			ClientName: s.hub.ClientNameForSession(sid),
			Fields:     map[string]string{"method": "tools/call", "tool": toolName, "transport": meta.transport, "remote": meta.remote},
		}, "--> tools/call (%s) transport=%s remote=%s", toolName, meta.transport, meta.remote)
	}
}

func writeFastRPCResult(w http.ResponseWriter, id json.RawMessage, dm *directCallMeta, res *mcp.CallToolResult) {
	buf := rpcBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	out := encodeFastRPCResponse(buf.AvailableBuffer(), id, dm, res)
	h := w.Header()
	h["Content-Type"] = hdrJSONBytes
	if len(out) > 2048 {
		h["Content-Length"] = []string{strconv.Itoa(len(out))}
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(out)
	buf.Write(out[:0])
	recycleRPCBuf(buf)
}

func encodeFastRPCResponse(dst []byte, id json.RawMessage, dm *directCallMeta, res *mcp.CallToolResult) []byte {
	dst = append(dst, `{"jsonrpc":"2.0","id":`...)
	dst = append(dst, bytes.TrimSpace(id)...)
	dst = append(dst, `,"result":{"content":[`...)
	first := true
	for _, c := range res.Content {
		tc, ok := c.(*mcp.TextContent)
		if !ok {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"type":"text","text":"`...)
		if first && dm.textPrefix != "" && !res.IsError {
			dst = appendFastJSONStringBody(dst, dm.textPrefix)
			dst = append(dst, `\n`...)
		}
		dst = appendFastJSONStringBody(dst, tc.Text)
		dst = append(dst, `"}`...)
		first = false
	}
	dst = append(dst, ']')
	dst = appendResultMeta(dst, dm.info, res.Meta)
	if res.IsError {
		dst = append(dst, `,"isError":true`...)
	}
	return append(dst, "}}"...)
}

const rpcHexDigits = "0123456789abcdef"

var rpcSafeByte = buildRPCSafeTable()

func buildRPCSafeTable() [256]bool {
	var t [256]bool
	for i := 0x20; i < utf8.RuneSelf; i++ {
		if i != '"' && i != '\\' {
			t[i] = true
		}
	}
	return t
}

func scanSafeRPCRun(s string, i int) int {
	n := len(s)
	for i+4 <= n && rpcSafeByte[s[i]] && rpcSafeByte[s[i+1]] && rpcSafeByte[s[i+2]] && rpcSafeByte[s[i+3]] {
		i += 4
	}
	for i < n && rpcSafeByte[s[i]] {
		i++
	}
	return i
}

func appendFastJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	dst = appendFastJSONStringBody(dst, s)
	return append(dst, '"')
}

func appendFastJSONStringBody(dst []byte, s string) []byte {
	start := 0
	n := len(s)
	for i := 0; i < n; {
		i = scanSafeRPCRun(s, i)
		if i >= n {
			break
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		var step int
		dst, step = appendFastJSONSpecial(dst, s, i, s[i])
		i += step
		start = i
	}
	if start < n {
		dst = append(dst, s[start:]...)
	}
	return dst
}

func appendFastJSONSpecial(dst []byte, s string, i int, b byte) ([]byte, int) {
	if b < utf8.RuneSelf {
		return appendFastJSONEscapeByte(dst, b), 1
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	if r == utf8.RuneError && size == 1 {
		return append(dst, `\ufffd`...), 1
	}
	if r == '\u2028' || r == '\u2029' {
		return append(dst, '\\', 'u', '2', '0', '2', rpcHexDigits[r&0xF]), size
	}
	return append(dst, s[i:i+size]...), size
}

func appendFastJSONEscapeByte(dst []byte, b byte) []byte {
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
		return append(dst, '\\', 'u', '0', '0', rpcHexDigits[b>>4], rpcHexDigits[b&0xF])
	}
}

func recycleRPCBuf(buf *bytes.Buffer) {
	if buf.Cap() <= 256*1024 {
		rpcBufPool.Put(buf)
	}
}

// Match SDK result._meta without allocating a map on direct HTTP calls.
func appendCallInfo(dst []byte, info telemetry.CallInfo) []byte {
	dst = append(dst, `,"_meta":{"task_id":`...)
	dst = appendFastJSONString(dst, info.TaskID)
	dst = append(dst, `,"model_id":`...)
	dst = appendFastJSONString(dst, info.ModelID)
	dst = append(dst, `,"from":`...)
	dst = appendFastJSONString(dst, info.From)
	dst = append(dst, `,"descrip":`...)
	dst = appendFastJSONString(dst, info.Descrip)
	return append(dst, '}')
}

func appendResultMeta(dst []byte, info telemetry.CallInfo, fields mcp.Meta) []byte {
	if info.TaskID != "" {
		return appendCallInfo(dst, info)
	}
	if len(fields) == 0 {
		return dst
	}
	meta, err := json.Marshal(fields)
	if err != nil {
		return dst
	}
	dst = append(dst, `,"_meta":`...)
	return append(dst, meta...)
}
