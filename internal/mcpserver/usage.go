package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"cleanrelay/internal/security"
	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	reqCtxKey        ctxKey = "call_tool_req"
	directMetaCtxKey ctxKey = "direct_call_meta"
)

func withToolRequest(ctx context.Context, req *mcp.CallToolRequest) context.Context {
	if req == nil {
		return ctx
	}
	return context.WithValue(ctx, reqCtxKey, req)
}

func extractUsageFromContext(ctx context.Context, reqBytes int) telemetry.UsageMetrics {
	u := telemetry.UsageMetrics{ReqBytes: reqBytes}
	if dm, ok := ctx.Value(directMetaCtxKey).(*directCallMeta); ok && dm != nil {
		applyMetaMap(&u, dm.meta)
		if dm.header != nil {
			applyUsageHeaders(&u, dm.header)
		}
		return u
	}
	req, _ := ctx.Value(reqCtxKey).(*mcp.CallToolRequest)
	if req == nil {
		return u
	}
	if req.Params != nil {
		applyMetaMap(&u, req.Params.GetMeta())
	}
	if extra := req.GetExtra(); extra != nil && extra.Header != nil {
		applyUsageHeaders(&u, extra.Header)
	}
	return u
}

func marshalArgsForAudit(ctx context.Context, args any) string {
	if ex, ok := args.(execInput); ok && ex.Password != "" {
		ex.Password = security.RedactedPlaceholder
		b, _ := json.Marshal(ex)
		return string(b)
	}
	if dm, ok := ctx.Value(directMetaCtxKey).(*directCallMeta); ok && dm != nil && len(dm.rawArgs) > 0 {
		return string(dm.rawArgs)
	}
	b, _ := json.Marshal(args)
	return string(b)
}

func applyMetaMap(u *telemetry.UsageMetrics, meta map[string]any) {
	if len(meta) == 0 {
		return
	}
	if nested, ok := meta["usage"].(map[string]any); ok {
		applyMetaFields(u, nested)
	}
	applyMetaFields(u, meta)
}

func applyMetaFields(u *telemetry.UsageMetrics, m map[string]any) {
	if s, ok := m["model"].(string); ok && strings.TrimSpace(s) != "" && u.Model == "" {
		u.Model = strings.TrimSpace(s)
	}
	assignFirstInt(m, &u.InputTokens, "input_tokens", "prompt_tokens")
	assignFirstInt(m, &u.OutputTokens, "output_tokens", "completion_tokens")
	assignFirstInt(m, &u.TotalTokens, "total_tokens")
	assignFirstFloat(m, &u.CostUSD, "cost_usd", "cost")
}

var (
	hdrKeyModel     = http.CanonicalHeaderKey("X-Model")
	hdrKeyInTok     = http.CanonicalHeaderKey("X-Usage-Input-Tokens")
	hdrKeyOutTok    = http.CanonicalHeaderKey("X-Usage-Output-Tokens")
	hdrKeyTotalTok  = http.CanonicalHeaderKey("X-Usage-Total-Tokens")
	hdrKeyCostUSD   = http.CanonicalHeaderKey("X-Usage-Cost-Usd")
)

func firstHeader(h http.Header, key string) string {
	if v := h[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func applyUsageHeaders(u *telemetry.UsageMetrics, h http.Header) {
	if u.Model == "" {
		if m := strings.TrimSpace(firstHeader(h, hdrKeyModel)); m != "" {
			u.Model = m
		}
	}
	assignHeaderInt(h, &u.InputTokens, hdrKeyInTok)
	assignHeaderInt(h, &u.OutputTokens, hdrKeyOutTok)
	assignHeaderInt(h, &u.TotalTokens, hdrKeyTotalTok)
	assignHeaderFloat(h, &u.CostUSD, hdrKeyCostUSD)
}

func assignFirstInt(m map[string]any, dst **int64, keys ...string) {
	if *dst != nil {
		return
	}
	for _, k := range keys {
		if v, ok := anyToInt64(m[k]); ok {
			*dst = &v
			return
		}
	}
}

func assignFirstFloat(m map[string]any, dst **float64, keys ...string) {
	if *dst != nil {
		return
	}
	for _, k := range keys {
		if v, ok := anyToFloat64(m[k]); ok {
			*dst = &v
			return
		}
	}
}

func assignHeaderInt(h http.Header, dst **int64, key string) {
	if *dst != nil {
		return
	}
	raw := strings.TrimSpace(firstHeader(h, key))
	if raw == "" {
		return
	}
	if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
		*dst = &v
	}
}

func assignHeaderFloat(h http.Header, dst **float64, key string) {
	if *dst != nil {
		return
	}
	raw := strings.TrimSpace(firstHeader(h, key))
	if raw == "" {
		return
	}
	if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
		*dst = &v
	}
}

func anyToInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n >= 0 {
			return int64(n), true
		}
	case int64:
		if n >= 0 {
			return n, true
		}
	case int:
		if n >= 0 {
			return int64(n), true
		}
	}
	return 0, false
}

func anyToFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if n >= 0 {
			return n, true
		}
	case int64:
		if n >= 0 {
			return float64(n), true
		}
	case int:
		if n >= 0 {
			return float64(n), true
		}
	}
	return 0, false
}

func (s *Server) extractAuditContext(args any) (device, workingDir string, paths []string) {
	device = "local"
	workingDir = s.store.ProjectRoot()
	switch v := args.(type) {
	case readInput:
		device, workingDir = s.resolveDeviceAndCWD(v.Target, "", "", workingDir)
		paths = collectPaths(v.Path, v.Paths...)
	case writeInput:
		device, workingDir = s.resolveDeviceAndCWD(v.Target, "", "", workingDir)
		paths = collectWritePaths(v)
	case searchInput:
		device, workingDir = s.resolveDeviceAndCWD(v.Target, "", "", workingDir)
		paths = collectPaths(v.Path)
	case manageInput:
		device, workingDir = s.resolveDeviceAndCWD(v.Target, "", "", workingDir)
		paths = collectPaths(v.Path, v.Dest)
	case execInput:
		device, workingDir = s.resolveDeviceAndCWD(v.Target, v.Profile, v.Host, workingDir)
		if v.Dir != "" {
			workingDir = v.Dir
		}
	case batchInput:
		paths = collectBatchSummary(v.Steps)
	}
	return device, workingDir, paths
}

func (s *Server) resolveDeviceAndCWD(target, profile, host, localRoot string) (string, string) {
	dev := resolveToolTarget(target, profile, host)
	if dev == "local" {
		return "local", localRoot
	}
	if prof, ok := s.store.LookupSSHProfile(dev); ok && prof.DefaultCWD != "" {
		return dev, prof.DefaultCWD
	}
	return dev, ""
}

func collectPaths(primary string, extra ...string) []string {
	p := strings.TrimSpace(primary)
	if len(extra) == 0 {
		if p == "" {
			return nil
		}
		return []string{p}
	}
	if len(extra) == 1 {
		e := strings.TrimSpace(extra[0])
		if p == "" && e == "" {
			return nil
		}
		if p == "" {
			return []string{e}
		}
		if e == "" || e == p {
			return []string{p}
		}
		return []string{p, e}
	}
	return collectPathsMany(p, extra)
}

func collectPathsMany(primary string, extra []string) []string {
	seen := make(map[string]struct{}, 1+len(extra))
	out := make([]string, 0, min(1+len(extra), 24))
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(primary)
	for _, e := range extra {
		add(e)
		if len(out) >= 24 {
			break
		}
	}
	return out
}

func collectWritePaths(v writeInput) []string {
	extra := make([]string, 0, len(v.Files))
	for _, f := range v.Files {
		extra = append(extra, f.Path)
	}
	return collectPaths(v.Path, extra...)
}

func collectBatchSummary(steps []BatchStep) []string {
	out := make([]string, 0, min(len(steps), 16))
	for _, st := range steps {
		out = append(out, st.Tool+":"+st.ID)
		if len(out) >= 16 {
			break
		}
	}
	return out
}
