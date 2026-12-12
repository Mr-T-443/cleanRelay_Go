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
	meta    map[string]any
	header  http.Header
	rawArgs json.RawMessage
}

type fastRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type fastCallToolParams struct {
	Name           string          `json:"name"`
	Arguments      json.RawMessage `json:"arguments"`
	Meta           map[string]any  `json:"_meta"`
	InputResponses json.RawMessage `json:"inputResponses"`
	RequestState   string          `json:"requestState"`
}

type fastRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  fastCallResult  `json:"result"`
}

type fastCallResult struct {
	Content []fastTextContent `json:"content"`
	IsError bool              `json:"isError,omitempty"`
}

type fastTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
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
// stdlib encoding/json and pooled buffers, avoiding per-request ephemeral SDK session/transport
// setup and 32 KiB decoder allocations. Returns false (with r.Body restored) on any non-fast
// method, batch array, invalid header, or parse/validation edge case so go-sdk handles it identically.
func (s *Server) tryFastMCPPost(w http.ResponseWriter, r *http.Request) bool {
	if !fastRPCHeadersOK(r) {
		return false
	}
	buf, ok := readBoundedFastBody(r)
	if !ok {
		return false
	}
	defer recycleRPCBuf(buf)

	env, params, ok := parseFastToolEnvelope(buf.Bytes())
	if !ok {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	handler, ok := fastToolHandlers[params.Name]
	if !ok {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	meta := extractRemoteMeta(r, "streamable-http")
	ctx := context.WithValue(r.Context(), remoteCtxKey, meta)
	ctx = context.WithValue(ctx, directMetaCtxKey, directCallMeta{
		meta:    params.Meta,
		header:  r.Header,
		rawArgs: params.Arguments,
	})
	res, handled, err := handler(s, ctx, meta, normalizeFastArgs(params.Arguments))
	if !handled || err != nil {
		restoreRequestBody(r, bytes.Clone(buf.Bytes()))
		return false
	}
	writeFastRPCResult(w, env.ID, res)
	return true
}

func parseFastToolEnvelope(raw []byte) (fastRPCRequest, fastCallToolParams, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return fastRPCRequest{}, fastCallToolParams{}, false
	}
	var env fastRPCRequest
	if err := json.Unmarshal(trimmed, &env); err != nil || !isFastToolCall(env) {
		return fastRPCRequest{}, fastCallToolParams{}, false
	}
	var params fastCallToolParams
	if err := json.Unmarshal(env.Params, &params); err != nil || !isFastCallParams(params) {
		return fastRPCRequest{}, fastCallToolParams{}, false
	}
	return env, params, true
}

func fastHandleRead(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in readInput
	if json.Unmarshal(args, &in) != nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "read")
	res, _, err := s.handleRead(ctx, in)
	return res, true, err
}

func fastHandleWrite(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in writeInput
	if json.Unmarshal(args, &in) != nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "write")
	res, _, err := s.handleWrite(ctx, in)
	return res, true, err
}

func fastHandleSearch(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in searchInput
	if json.Unmarshal(args, &in) != nil || in.Query == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "search")
	res, _, err := s.handleSearch(ctx, in)
	return res, true, err
}

func fastHandleManage(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in manageInput
	if json.Unmarshal(args, &in) != nil || in.Op == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "manage")
	res, _, err := s.handleManage(ctx, in)
	return res, true, err
}

func fastHandleExec(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in execInput
	if json.Unmarshal(args, &in) != nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "exec")
	res, _, err := s.handleExec(ctx, in)
	return res, true, err
}

func fastHandleBatch(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in batchInput
	if json.Unmarshal(args, &in) != nil || in.Steps == nil {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "batch")
	res, _, err := s.handleBatch(ctx, in)
	return res, true, err
}

func fastHandleHistory(s *Server, ctx context.Context, meta remoteMeta, args []byte) (*mcp.CallToolResult, bool, error) {
	var in historyInput
	if json.Unmarshal(args, &in) != nil || in.Op == "" {
		return nil, false, nil
	}
	s.recordFastToolSession(meta, "history")
	res, _, err := s.handleHistory(ctx, in)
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
	n, err := io.Copy(buf, io.LimitReader(r.Body, maxFastRPCBodyBytes+1))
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

func isFastToolCall(env fastRPCRequest) bool {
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

func writeFastRPCResult(w http.ResponseWriter, id json.RawMessage, res *mcp.CallToolResult) {
	content := make([]fastTextContent, 0, len(res.Content))
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			content = append(content, fastTextContent{Type: "text", Text: tc.Text})
		}
	}
	buf := rpcBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(fastRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  fastCallResult{Content: content, IsError: res.IsError},
	})
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	h := w.Header()
	h["Content-Type"] = hdrJSONBytes
	h["Content-Length"] = []string{strconv.Itoa(len(b))}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
	recycleRPCBuf(buf)
}

func recycleRPCBuf(buf *bytes.Buffer) {
	if buf.Cap() <= 256*1024 {
		rpcBufPool.Put(buf)
	}
}
