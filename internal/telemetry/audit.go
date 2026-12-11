package telemetry

import (
	"slices"
	"strings"
)

const (
	inlineArgsBytes   = 16_384
	inlineResultBytes = 32_768
)

// EstimateTokens estimates LLM token count from UTF-8 text (~4 chars/token heuristic).
func EstimateTokens(text string) int64 {
	n := len(text)
	if n == 0 {
		return 0
	}
	return int64((n + 3) / 4)
}

// EstimateTokensFromBytes estimates LLM token count from raw payload byte length.
func EstimateTokensFromBytes(n int) int64 {
	if n <= 0 {
		return 0
	}
	return int64((n + 3) / 4)
}

// PopulateEstimatedTokens fills estimated input/output token fields and sets TokenSource
// ("actual", "estimated", or "mixed") without overwriting provider-reported actual tokens.
func PopulateEstimatedTokens(u *UsageMetrics, reqText, respText string) {
	if u.EstInputTokens == 0 {
		u.EstInputTokens = estimateTokenMetric(reqText, u.ReqBytes)
	}
	if u.EstOutputTokens == 0 {
		u.EstOutputTokens = estimateTokenMetric(respText, u.RespBytes)
	}
	u.TokenSource = resolveTokenSource(u.InputTokens != nil, u.OutputTokens != nil)
}

func estimateTokenMetric(text string, fallbackBytes int) int64 {
	if text != "" {
		return EstimateTokens(text)
	}
	return EstimateTokensFromBytes(fallbackBytes)
}

func resolveTokenSource(hasIn, hasOut bool) string {
	switch {
	case hasIn && hasOut:
		return "actual"
	case hasIn || hasOut:
		return "mixed"
	default:
		return "estimated"
	}
}

func effectiveUsageTokens(u UsageMetrics) (actIn, actOut, estIn, estOut int64) {
	if u.InputTokens != nil {
		actIn = *u.InputTokens
	} else {
		estIn = u.EstInputTokens
	}
	if u.OutputTokens != nil {
		actOut = *u.OutputTokens
	} else {
		estOut = u.EstOutputTokens
	}
	return actIn, actOut, estIn, estOut
}

func clipForSummary(e AuditEntry) AuditEntry {
	e.ArgsLen = len(e.Args)
	e.ResultLen = len(e.Result)
	if len(e.Args) > inlineArgsBytes {
		e.Args = e.Args[:inlineArgsBytes]
		e.ArgsClipped = true
	}
	if len(e.Result) > inlineResultBytes {
		e.Result = e.Result[:inlineResultBytes]
		e.ResultClipped = true
	}
	if len(e.Paths) > 0 {
		e.Paths = slices.Clone(e.Paths)
	}
	return e
}

// GetAudit returns the complete, un-truncated AuditEntry by ID.
func (h *Hub) GetAudit(id string) (AuditEntry, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot, ok := h.auditIdx[id]
	if !ok {
		return AuditEntry{}, false
	}
	e := h.audit[slot]
	e.ArgsLen = len(e.Args)
	e.ResultLen = len(e.Result)
	if len(e.Paths) > 0 {
		e.Paths = slices.Clone(e.Paths)
	}
	return e, true
}

// ClientNameForSession looks up the last known MCP client name for a session ID.
func (h *Hub) ClientNameForSession(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	h.mu.RLock()
	rec := h.clients[sessionID]
	var name string
	if rec != nil {
		name = rec.rec.Name
	}
	h.mu.RUnlock()
	return name
}

// FilterLogs returns newest-first logs matching optional filters without cloning the full ring.
func (h *Hub) FilterLogs(level, component, device, sessionID, tool, query string, limit int) []LogEntry {
	lvl := strings.ToLower(strings.TrimSpace(level))
	comp := strings.ToUpper(strings.TrimSpace(component))
	dev := strings.ToLower(strings.TrimSpace(device))
	sess := strings.TrimSpace(sessionID)
	tl := strings.ToLower(strings.TrimSpace(tool))
	q := strings.ToLower(strings.TrimSpace(query))

	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.logCount == 0 {
		return []LogEntry{}
	}
	if limit <= 0 || limit > h.logCount {
		limit = h.logCount
	}
	capN := h.logCap
	if capN <= 0 {
		capN = len(h.logs)
	}
	out := make([]LogEntry, 0, min(limit, 64))
	for i := h.logCount - 1; i >= 0; i-- {
		e := h.logs[(h.logHead+i)%capN]
		if !matchLogEntry(e, lvl, comp, dev, sess, tl, q) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func matchLogEntry(e LogEntry, lvl, comp, dev, sess, tl, q string) bool {
	if !matchFilterFold(e.Level, lvl) || !matchFilterFold(e.Component, comp) ||
		!matchFilterFold(e.Device, dev) || !matchFilterFold(e.Tool, tl) {
		return false
	}
	if sess != "" && sess != "all" && e.SessionID != sess {
		return false
	}
	return q == "" || logContainsQuery(e, q)
}

func matchFilterFold(val, filter string) bool {
	return filter == "" || strings.EqualFold(filter, "all") || strings.EqualFold(val, filter)
}

func logContainsQuery(e LogEntry, q string) bool {
	if strings.Contains(strings.ToLower(e.Message), q) ||
		strings.Contains(strings.ToLower(e.Component), q) ||
		strings.Contains(strings.ToLower(e.Error), q) ||
		strings.Contains(strings.ToLower(e.Device), q) ||
		strings.Contains(strings.ToLower(e.Tool), q) ||
		strings.Contains(strings.ToLower(e.SessionID), q) {
		return true
	}
	for k, v := range e.Fields {
		if strings.Contains(strings.ToLower(k), q) || strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}
