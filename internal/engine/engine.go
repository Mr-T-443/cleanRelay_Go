// Package engine provides a transport-agnostic, embeddable tool execution core
// usable from MCP servers, CLI coding harnesses, or GUI applications.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"cleanrelay/internal/config"
	"cleanrelay/internal/history"
	"cleanrelay/internal/security"
)

const maxSessions = 64

// SessionInfo tracks per-client working directory, bootstrap status, and call count.
type SessionInfo struct {
	SessionID     string    `json:"session_id"`
	ClientName    string    `json:"client_name"`
	ClientVersion string    `json:"client_version"`
	CWD           string    `json:"cwd"`
	Bootstrapped  bool      `json:"bootstrapped"`
	CreatedAt     time.Time `json:"created_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	CallCount     uint64    `json:"call_count"`
}

// ToolResult captures a native tool execution outcome.
type ToolResult struct {
	Output     string `json:"output"`
	IsError    bool   `json:"is_error"`
	Elevated   bool   `json:"elevated,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Timestamp  string `json:"timestamp"`
}

// ToolHandler executes a registered tool given session context and raw JSON arguments.
type ToolHandler func(ctx context.Context, sessionID string, args json.RawMessage) ToolResult

// ToolSpec describes a callable tool in the engine registry.
type ToolSpec struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Mode        string      `json:"mode"`
	Handler     ToolHandler `json:"-"`
}

// Engine owns the deterministic tool registry, session state, redactor, and history store.
type Engine struct {
	mu       sync.RWMutex
	store    *config.Store
	redactor *security.Redactor
	history  *history.Store
	tools    []ToolSpec
	toolIdx  map[string]int
	sessions map[string]*SessionInfo
}

// New constructs a transport-agnostic Engine.
func New(store *config.Store, redactor *security.Redactor, hist *history.Store) *Engine {
	return &Engine{
		store:    store,
		redactor: redactor,
		history:  hist,
		toolIdx:  make(map[string]int),
		sessions: make(map[string]*SessionInfo),
	}
}

func (e *Engine) Store() *config.Store        { return e.store }
func (e *Engine) Redactor() *security.Redactor { return e.redactor }
func (e *Engine) History() *history.Store     { return e.history }

// RegisterTool inserts or replaces a tool and keeps the registry sorted alphabetically
// for deterministic LLM prompt-cache prefixes.
func (e *Engine) RegisterTool(spec ToolSpec) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if idx, exists := e.toolIdx[spec.Name]; exists {
		e.tools[idx] = spec
	} else {
		e.tools = append(e.tools, spec)
	}
	slices.SortFunc(e.tools, func(a, b ToolSpec) int {
		return strings.Compare(a.Name, b.Name)
	})
	clear(e.toolIdx)
	for i, t := range e.tools {
		e.toolIdx[t.Name] = i
	}
}

// ListTools returns registered tools in deterministic alphabetical order.
func (e *Engine) ListTools() []ToolSpec {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return slices.Clone(e.tools)
}

// TouchSession creates or updates a session entry, returning its current snapshot.
func (e *Engine) TouchSession(sessionID, clientName, clientVersion string) SessionInfo {
	if sessionID == "" {
		sessionID = "default"
	}
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	info, ok := e.sessions[sessionID]
	if !ok {
		e.evictOldestLocked()
		info = &SessionInfo{
			SessionID:     sessionID,
			ClientName:    clientName,
			ClientVersion: clientVersion,
			CWD:           e.defaultCWD(),
			CreatedAt:     now,
			LastSeenAt:    now,
		}
		e.sessions[sessionID] = info
	} else {
		if clientName != "" {
			info.ClientName = clientName
		}
		if clientVersion != "" {
			info.ClientVersion = clientVersion
		}
		info.LastSeenAt = now
	}
	return *info
}

// SessionCWD returns the session's current working directory (falling back to ProjectRoot).
func (e *Engine) SessionCWD(sessionID string) string {
	e.mu.RLock()
	info, ok := e.sessions[sessionID]
	var cwd string
	if ok {
		cwd = info.CWD
	}
	e.mu.RUnlock()
	if cwd != "" {
		return cwd
	}
	return e.defaultCWD()
}

// SetSessionCWD updates a session's working directory.
func (e *Engine) SetSessionCWD(sessionID, newCWD string) {
	if sessionID == "" {
		sessionID = "default"
	}
	e.mu.Lock()
	info, ok := e.sessions[sessionID]
	if !ok {
		info = &SessionInfo{SessionID: sessionID, CreatedAt: time.Now()}
		e.sessions[sessionID] = info
	}
	info.CWD = newCWD
	info.LastSeenAt = time.Now()
	e.mu.Unlock()
}

// ListSessions returns active sessions sorted by most recently seen.
func (e *Engine) ListSessions() []SessionInfo {
	e.mu.RLock()
	out := make([]SessionInfo, 0, len(e.sessions))
	for _, s := range e.sessions {
		out = append(out, *s)
	}
	e.mu.RUnlock()
	slices.SortFunc(out, func(a, b SessionInfo) int {
		return b.LastSeenAt.Compare(a.LastSeenAt)
	})
	return out
}

// CallTool invokes a registered tool natively without MCP or HTTP framing,
// recording redacted history when enabled.
func (e *Engine) CallTool(ctx context.Context, sessionID, toolName string, args json.RawMessage) ToolResult {
	if sessionID == "" {
		sessionID = "default"
	}
	e.mu.RLock()
	idx, ok := e.toolIdx[toolName]
	var handler ToolHandler
	if ok {
		handler = e.tools[idx].Handler
	}
	e.mu.RUnlock()

	t0 := time.Now()
	ts := t0.UTC().Format(time.RFC3339)
	if !ok || handler == nil {
		return ToolResult{Output: fmt.Sprintf("unknown tool %q", toolName), IsError: true, Timestamp: ts}
	}
	e.bumpSessionCalls(sessionID)
	res := handler(ctx, sessionID, args)
	if res.Timestamp == "" {
		res.Timestamp = ts
	}
	if res.DurationMs == 0 {
		res.DurationMs = time.Since(t0).Milliseconds()
	}
	if e.redactor != nil {
		res.Output = e.redactor.Scrub(res.Output)
	}
	if e.history != nil {
		_, _ = e.history.RecordCall(history.EntryRecord{
			SessionID:     sessionID,
			TimestampUTC:  res.Timestamp,
			ToolName:      toolName,
			Target:        extractTarget(args),
			ArgumentsJSON: string(args),
			OutputText:    res.Output,
			IsError:       res.IsError,
			DurationMs:    res.DurationMs,
			Elevated:      res.Elevated,
		})
	}
	return res
}

func (e *Engine) bumpSessionCalls(sessionID string) {
	now := time.Now()
	e.mu.Lock()
	info, ok := e.sessions[sessionID]
	if !ok {
		e.evictOldestLocked()
		info = &SessionInfo{SessionID: sessionID, CWD: e.defaultCWD(), CreatedAt: now}
		e.sessions[sessionID] = info
	}
	info.LastSeenAt = now
	info.CallCount++
	e.mu.Unlock()
}

func (e *Engine) evictOldestLocked() {
	if len(e.sessions) < maxSessions {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	for k, v := range e.sessions {
		if oldestKey == "" || v.LastSeenAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.LastSeenAt
		}
	}
	if oldestKey != "" {
		delete(e.sessions, oldestKey)
	}
}

func (e *Engine) defaultCWD() string {
	if e.store != nil {
		return e.store.ProjectRoot()
	}
	return "."
}

func extractTarget(args json.RawMessage) string {
	var probe struct {
		Target  string `json:"target"`
		Profile string `json:"profile"`
		Host    string `json:"host"`
	}
	if json.Unmarshal(args, &probe) != nil {
		return "local"
	}
	if t := strings.TrimSpace(probe.Target); t != "" {
		return t
	}
	if p := strings.TrimSpace(probe.Profile); p != "" {
		return p
	}
	if h := strings.TrimSpace(probe.Host); h != "" {
		return h
	}
	return "local"
}
