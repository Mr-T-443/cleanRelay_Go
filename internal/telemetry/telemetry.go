package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Level int

const (
	LevelTrace Level = iota
	LevelDebug
	LevelInfo
	LevelWarn
	LevelError
)

const (
	maxAuditEntries = 500
	maxLogEntries   = 2000
	minLogEntries   = 200
	capLogEntries   = 20000
)

type Event struct {
	Type string
	Data any
}

// LogContext attaches structured execution context to a diagnostic log entry.
type LogContext struct {
	SessionID  string
	ClientName string
	Device     string
	Tool       string
	RequestID  string
	DurationMs int64
	Error      string
	Fields     map[string]string
}

type LogEntry struct {
	Seq        uint64            `json:"seq"`
	Timestamp  string            `json:"ts"`
	Level      string            `json:"level"`
	Component  string            `json:"component"`
	Message    string            `json:"message"`
	SessionID  string            `json:"session_id,omitempty"`
	ClientName string            `json:"client_name,omitempty"`
	Device     string            `json:"device,omitempty"`
	Tool       string            `json:"tool,omitempty"`
	RequestID  string            `json:"request_id,omitempty"`
	DurationMs int64             `json:"duration_ms,omitempty"`
	Error      string            `json:"error,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
}

// UsageMetrics stores provider-exposed token/cost telemetry plus estimated tokens and exact payload bytes.
type UsageMetrics struct {
	Model           string   `json:"model,omitempty"`
	InputTokens     *int64   `json:"input_tokens,omitempty"`
	OutputTokens    *int64   `json:"output_tokens,omitempty"`
	TotalTokens     *int64   `json:"total_tokens,omitempty"`
	EstInputTokens  int64    `json:"est_input_tokens,omitempty"`
	EstOutputTokens int64    `json:"est_output_tokens,omitempty"`
	TokenSource     string   `json:"token_source,omitempty"` // actual | estimated | mixed
	CostUSD         *float64 `json:"cost_usd,omitempty"`
	ReqBytes        int      `json:"req_bytes,omitempty"`
	RespBytes       int      `json:"resp_bytes,omitempty"`
}

type AuditEntry struct {
	ID            string       `json:"id"`
	Timestamp     string       `json:"ts"`
	Tool          string       `json:"tool"`
	Mode          string       `json:"mode"`
	Decision      string       `json:"decision,omitempty"`
	SessionID     string       `json:"session_id,omitempty"`
	ClientName    string       `json:"client_name,omitempty"`
	Device        string       `json:"device,omitempty"`
	WorkingDir    string       `json:"working_dir,omitempty"`
	Paths         []string     `json:"paths,omitempty"`
	Target        string       `json:"target"`
	SSHProfile    string       `json:"ssh_profile,omitempty"`
	SSHTarget     string       `json:"ssh_target,omitempty"`
	Args          string       `json:"args"`
	ArgsLen       int          `json:"args_len,omitempty"`
	ArgsClipped   bool         `json:"args_clipped,omitempty"`
	Status        string       `json:"status"`
	Result        string       `json:"result,omitempty"`
	ResultLen     int          `json:"result_len,omitempty"`
	ResultClipped bool         `json:"result_clipped,omitempty"`
	Error         string       `json:"error,omitempty"`
	Hint          string       `json:"hint,omitempty"`
	DurationMs    int64        `json:"ms"`
	GateWaitMs    int64        `json:"gate_wait_ms,omitempty"`
	ExecMs        int64        `json:"exec_ms,omitempty"`
	CacheHit      bool         `json:"cache_hit,omitempty"`
	Usage         UsageMetrics `json:"usage,omitempty"`
}

type ClientRecord struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Version    string    `json:"version"`
	Protocol   string    `json:"protocol"`
	Transport  string    `json:"transport"`
	Remote     string    `json:"remote"`
	FirstSeen  time.Time `json:"first_seen"`
	LastSeen   time.Time `json:"last_seen"`
	Requests   int64     `json:"requests"`
}

type ToolMetric struct {
	Name                 string `json:"name"`
	Calls                int64  `json:"calls"`
	Errors               int64  `json:"errors"`
	AvgMs                int64  `json:"avg_ms"`
	MinMs                int64  `json:"min_ms"`
	MaxMs                int64  `json:"max_ms"`
	LastMs               int64  `json:"last_ms"`
	P95Ms                int64  `json:"p95_ms"`
	TotalBytes           int64  `json:"total_bytes"`
	InputTokens          int64  `json:"input_tokens"`
	OutputTokens         int64  `json:"output_tokens"`
	ActualInputTokens    int64  `json:"actual_input_tokens"`
	ActualOutputTokens   int64  `json:"actual_output_tokens"`
	EstimatedInputTokens int64  `json:"estimated_input_tokens"`
	EstimatedOutputTokens int64 `json:"estimated_output_tokens"`
	totalMs              int64
	recentMs             [64]int64
	recentPos            int
	recentLen            int
}

type StatsSnapshot struct {
	TotalCalls            int64   `json:"total_calls"`
	TotalErrors           int64   `json:"total_errors"`
	TotalBlocked          int64   `json:"total_blocked"`
	TotalDenied           int64   `json:"total_denied"`
	SafetyBlocks          int64   `json:"safety_blocks"`
	UptimeSec             int64   `json:"uptime_sec"`
	ErrorRatePct          float64 `json:"error_rate_pct"`
	AvgLatencyMs          int64   `json:"avg_latency_ms"`
	TotalReqBytes         int64   `json:"total_req_bytes"`
	TotalRespBytes        int64   `json:"total_resp_bytes"`
	TotalTokens           int64   `json:"total_tokens"`
	TotalInputTokens      int64   `json:"total_input_tokens"`
	TotalOutputTokens     int64   `json:"total_output_tokens"`
	ActualInputTokens     int64   `json:"actual_input_tokens"`
	ActualOutputTokens    int64   `json:"actual_output_tokens"`
	EstimatedInputTokens  int64   `json:"estimated_input_tokens"`
	EstimatedOutputTokens int64   `json:"estimated_output_tokens"`
	TotalCostUSD          float64 `json:"total_cost_usd"`
}

type SafetyEvent struct {
	Timestamp string `json:"ts"`
	Tool      string `json:"tool"`
	Action    string `json:"action"`
	RuleID    string `json:"rule_id"`
	Category  string `json:"category"`
	Target    string `json:"target"`
	Reason    string `json:"reason"`
}

type clientState struct {
	rec        ClientRecord
	lastSeenNs atomic.Int64
	requests   atomic.Int64
}

type secClockCache struct {
	sec int64
	hms string
}

type Hub struct {
	mu          sync.RWMutex
	level       atomic.Int32
	jsonLogs    bool
	useColor    bool
	stdioQuiet  bool
	logFile     *os.File
	startedAt   time.Time
	seq         atomic.Uint64
	version     atomic.Uint64
	subSeq      atomic.Uint64
	subCount    atomic.Int64
	subNotify   chan struct{}
	secClock    atomic.Pointer[secClockCache]
	subs        map[uint64]chan Event
	logSeq      atomic.Uint64
	logs        []LogEntry
	logHead     int
	logCount    int
	logCap      int
	audit       []AuditEntry
	auditHead   int
	auditCount  int
	safety      []SafetyEvent
	auditIdx    map[string]int
	clients     map[string]*clientState
	toolMetrics map[string]*ToolMetric
	scrubFn     func(string) string

	totalCalls     atomic.Int64
	totalErrors    atomic.Int64
	totalBlocked   atomic.Int64
	totalDenied    atomic.Int64
	safetyBlocks   atomic.Int64
	totalLatencyMs atomic.Int64
	totalReqBytes  atomic.Int64
	totalRespBytes atomic.Int64
	totalTokens    atomic.Int64
	actInTokens    atomic.Int64
	actOutTokens   atomic.Int64
	estInTokens    atomic.Int64
	estOutTokens   atomic.Int64
	totalCostMicro atomic.Int64
}

func NewHub(levelStr string, jsonLogs, stdioQuiet bool, logPath string) (*Hub, error) {
	h := &Hub{
		jsonLogs:    jsonLogs,
		stdioQuiet:  stdioQuiet,
		useColor:    isTTY(os.Stderr),
		startedAt:   time.Now(),
		subNotify:   make(chan struct{}, 1),
		subs:        make(map[uint64]chan Event),
		logs:        make([]LogEntry, maxLogEntries),
		logCap:      maxLogEntries,
		audit:       make([]AuditEntry, maxAuditEntries),
		auditIdx:    make(map[string]int, maxAuditEntries),
		clients:     make(map[string]*clientState),
		toolMetrics: make(map[string]*ToolMetric),
	}
	h.SetLevel(levelStr)
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, fmt.Errorf("open log file %q: %w", logPath, err)
		}
		h.logFile = f
	}
	return h, nil
}

func (h *Hub) Close() {
	h.mu.Lock()
	if h.logFile != nil {
		_ = h.logFile.Close()
		h.logFile = nil
	}
	h.mu.Unlock()
}

func (h *Hub) SetRedactor(fn func(string) string) {
	h.mu.Lock()
	h.scrubFn = fn
	h.mu.Unlock()
}

func (h *Hub) scrubLocked(s string) string {
	if s == "" || h.scrubFn == nil {
		return s
	}
	return h.scrubFn(s)
}

func (h *Hub) scrub(s string) string {
	if s == "" {
		return s
	}
	h.mu.RLock()
	fn := h.scrubFn
	h.mu.RUnlock()
	if fn == nil {
		return s
	}
	return fn(s)
}

// Version returns a monotonically increasing revision bumped on hub state changes.
func (h *Hub) Version() uint64 { return h.version.Load() }

func (h *Hub) SetLevel(s string) {
	h.level.Store(int32(parseLevel(s)))
}

func (h *Hub) Level() string {
	return levelName(Level(h.level.Load()))
}

// Enabled reports whether log level lvl passes the current hub threshold (lock-free).
func (h *Hub) Enabled(lvl Level) bool {
	return int32(lvl) >= h.level.Load()
}

// MaxLogs returns the current in-memory diagnostic log ring buffer capacity.
func (h *Hub) MaxLogs() int {
	h.mu.RLock()
	n := h.logCap
	h.mu.RUnlock()
	return n
}

// SetMaxLogs dynamically resizes the diagnostic log ring buffer (200-20000),
// preserving the most recent entries.
func (h *Hub) SetMaxLogs(capN int) {
	capN = max(minLogEntries, min(capN, capLogEntries))
	h.mu.Lock()
	if capN == h.logCap {
		h.mu.Unlock()
		return
	}
	keep := min(h.logCount, capN)
	next := make([]LogEntry, capN)
	start := h.logCount - keep
	for i := range keep {
		idx := (h.logHead + start + i) % h.logCap
		next[i] = h.logs[idx]
	}
	h.logs = next
	h.logCap = capN
	h.logHead = 0
	h.logCount = keep
	h.mu.Unlock()
	h.version.Add(1)
}

func (h *Hub) Subscribe() (<-chan Event, func()) {
	id := h.subSeq.Add(1)
	ch := make(chan Event, 128)
	h.mu.Lock()
	h.subs[id] = ch
	h.subCount.Store(int64(len(h.subs)))
	h.mu.Unlock()
	select {
	case h.subNotify <- struct{}{}:
	default:
	}
	return ch, func() {
		h.mu.Lock()
		if c, ok := h.subs[id]; ok {
			delete(h.subs, id)
			h.subCount.Store(int64(len(h.subs)))
			close(c)
		}
		h.mu.Unlock()
	}
}

// WaitForSubscribers blocks until at least one SSE subscriber connects or ctx is cancelled.
// Allows idle background loops to sleep with zero timer wakeups when no WebUI tabs are open.
func (h *Hub) WaitForSubscribers(ctx context.Context) bool {
	if h.subCount.Load() > 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-h.subNotify:
		return true
	}
}

func (h *Hub) cachedHMS(now time.Time) string {
	sec := now.Unix()
	if cur := h.secClock.Load(); cur != nil && cur.sec == sec {
		return cur.hms
	}
	var buf [12]byte
	hms := string(now.AppendFormat(buf[:0], "15:04:05"))
	h.secClock.Store(&secClockCache{sec: sec, hms: hms})
	return hms
}

// HasSubscribers reports whether any live SSE/dashboard client is listening.
func (h *Hub) HasSubscribers() bool {
	return h.subCount.Load() > 0
}

// SubscriberCount returns the number of active dashboard SSE subscribers.
func (h *Hub) SubscriberCount() int64 {
	return h.subCount.Load()
}

// UptimeSec returns seconds elapsed since hub creation without locking.
func (h *Hub) UptimeSec() int64 {
	return int64(time.Since(h.startedAt).Seconds())
}

func (h *Hub) Broadcast(ev Event) {
	if h.subCount.Load() == 0 {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (h *Hub) Log(lvl Level, component, format string, args ...any) {
	h.LogCtx(lvl, component, LogContext{}, format, args...)
}

// LogCtx records a structured diagnostic log entry with optional session, device, tool, and key-value context.
func (h *Hub) LogCtx(lvl Level, component string, lctx LogContext, format string, args ...any) {
	if int32(lvl) < h.level.Load() {
		return
	}
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	msg = h.scrub(msg)
	var tsBuf [32]byte
	ts := string(time.Now().AppendFormat(tsBuf[:0], "2006-01-02 15:04:05.000"))
	entry := LogEntry{
		Seq:        h.logSeq.Add(1),
		Timestamp:  ts,
		Level:      levelName(lvl),
		Component:  component,
		Message:    msg,
		SessionID:  lctx.SessionID,
		ClientName: lctx.ClientName,
		Device:     lctx.Device,
		Tool:       lctx.Tool,
		RequestID:  lctx.RequestID,
		DurationMs: lctx.DurationMs,
		Error:      h.scrub(lctx.Error),
		Fields:     h.scrubFields(lctx.Fields),
	}

	h.mu.Lock()
	h.pushLogLocked(entry)
	if !h.stdioQuiet || h.logFile != nil {
		h.writeSinkLocked(entry)
	}
	h.mu.Unlock()
	h.version.Add(1)

	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "log_added", Data: entry})
	}
}

func (h *Hub) scrubFields(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	h.mu.RLock()
	fn := h.scrubFn
	h.mu.RUnlock()
	if fn == nil {
		return in
	}
	for k, v := range in {
		if s := fn(v); s != v {
			in[k] = s
		}
	}
	return in
}

func (h *Hub) pushLogLocked(entry LogEntry) {
	capN := h.logCap
	if capN <= 0 {
		capN = len(h.logs)
	}
	if h.logCount < capN {
		slot := (h.logHead + h.logCount) % capN
		h.logs[slot] = entry
		h.logCount++
		return
	}
	h.logs[h.logHead] = entry
	h.logHead = (h.logHead + 1) % capN
}

func (h *Hub) writeSinkLocked(e LogEntry) {
	fileLine := formatPlainOrJSONLog(e, h.jsonLogs)
	if !h.stdioQuiet {
		if h.jsonLogs || !h.useColor {
			_, _ = os.Stderr.WriteString(fileLine)
		} else {
			_, _ = os.Stderr.WriteString(formatColorTTYLog(e))
		}
	}
	if h.logFile != nil {
		_, _ = h.logFile.WriteString(fileLine)
	}
}

func formatPlainOrJSONLog(e LogEntry, asJSON bool) string {
	if asJSON {
		b, _ := json.Marshal(e)
		return string(b) + "\n"
	}
	return fmt.Sprintf("%s [%-5s] [%-4s] %s\n", e.Timestamp, strings.ToUpper(e.Level), e.Component, e.Message)
}

func formatColorTTYLog(e LogEntry) string {
	shortTS := e.Timestamp
	if len(shortTS) >= 19 {
		shortTS = shortTS[11:19]
	}
	tag := e.Component
	if len(tag) > 4 {
		tag = tag[:4]
	}
	return fmt.Sprintf("\x1b[90m%s\x1b[0m \x1b[%sm%-4s\x1b[0m %s\n", shortTS, componentColor(e.Component, e.Level), tag, e.Message)
}

func componentColor(comp, lvl string) string {
	switch lvl {
	case "error":
		return "1;31"
	case "warn":
		return "33"
	case "debug", "trace":
		return "90"
	}
	switch comp {
	case "OK":
		return "32"
	case "SSH", "TUN":
		return "36"
	case "GATE", "SEC", "SAFE":
		return "33"
	case "CACH", "HIST":
		return "35"
	default:
		return "34"
	}
}

func (h *Hub) RecordClient(id, name, version, protocol, transport, remote string) {
	if id == "" {
		id = name + "@" + remote
	}
	now := time.Now()
	nowNs := now.UnixNano()
	if h.tryBumpClientFast(id, name, version, protocol, transport, remote, nowNs) {
		return
	}
	h.mu.Lock()
	st, ok := h.clients[id]
	metaChanged := !ok
	if !ok {
		st = &clientState{
			rec: ClientRecord{
				ID: id, Name: name, Version: version, Protocol: protocol,
				Transport: transport, Remote: remote, FirstSeen: now,
			},
		}
		h.clients[id] = st
	} else {
		metaChanged = updateClientMeta(&st.rec, name, version, protocol, transport, remote)
	}
	st.lastSeenNs.Store(nowNs)
	st.requests.Add(1)
	h.mu.Unlock()
	if metaChanged {
		h.version.Add(1)
		if h.subCount.Load() > 0 {
			h.Broadcast(Event{Type: "clients_changed", Data: h.ListClients()})
		}
	}
}

func (h *Hub) tryBumpClientFast(id, name, version, protocol, transport, remote string, nowNs int64) bool {
	h.mu.RLock()
	st, ok := h.clients[id]
	if !ok || clientMetaNeedsUpdate(st.rec, name, version, protocol, transport, remote) {
		h.mu.RUnlock()
		return false
	}
	st.lastSeenNs.Store(nowNs)
	st.requests.Add(1)
	h.mu.RUnlock()
	return true
}

func clientMetaNeedsUpdate(rec ClientRecord, name, version, protocol, transport, remote string) bool {
	return (name != "" && rec.Name != name) ||
		(version != "" && rec.Version != version) ||
		(protocol != "" && rec.Protocol != protocol) ||
		(transport != "" && rec.Transport != transport) ||
		(remote != "" && rec.Remote != remote)
}

func updateClientMeta(rec *ClientRecord, name, version, protocol, transport, remote string) bool {
	c1 := setIfChanged(&rec.Name, name)
	c2 := setIfChanged(&rec.Version, version)
	c3 := setIfChanged(&rec.Protocol, protocol)
	c4 := setIfChanged(&rec.Transport, transport)
	c5 := setIfChanged(&rec.Remote, remote)
	return c1 || c2 || c3 || c4 || c5
}

func setIfChanged(dst *string, val string) bool {
	if val == "" || *dst == val {
		return false
	}
	*dst = val
	return true
}

func (h *Hub) ListClients() []ClientRecord {
	h.mu.RLock()
	out := make([]ClientRecord, 0, len(h.clients))
	for _, st := range h.clients {
		cp := st.rec
		if ns := st.lastSeenNs.Load(); ns > 0 {
			cp.LastSeen = time.Unix(0, ns)
		}
		cp.Requests = st.requests.Load()
		out = append(out, cp)
	}
	h.mu.RUnlock()
	slices.SortFunc(out, func(a, b ClientRecord) int {
		return b.LastSeen.Compare(a.LastSeen)
	})
	return out
}

func (h *Hub) StartAudit(entry AuditEntry) string {
	now := time.Now()
	h.normalizeAuditStart(&entry, now)
	h.totalCalls.Add(1)

	h.mu.Lock()
	if entry.ClientName == "" && entry.SessionID != "" {
		if c := h.clients[entry.SessionID]; c != nil {
			entry.ClientName = c.rec.Name
		}
	}
	h.storeAuditLocked(entry)
	h.mu.Unlock()
	h.version.Add(1)

	if int32(LevelDebug) >= h.level.Load() {
		h.LogCtx(LevelDebug, "TOOL", LogContext{
			SessionID: entry.SessionID, ClientName: entry.ClientName,
			Device: entry.Device, Tool: entry.Tool, RequestID: entry.ID,
			Fields: buildAuditStartFields(entry),
		}, "--> %-7s mode=%s dev=%s target=%s", entry.Tool, entry.Mode, entry.Device, Truncate(entry.Target, 100))
	}
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_added", Data: clipForSummary(entry)})
		h.Broadcast(Event{Type: "stats", Data: h.Stats()})
	}
	return entry.ID
}

func (h *Hub) normalizeAuditStart(entry *AuditEntry, now time.Time) {
	if entry.ID == "" {
		var buf [40]byte
		b := append(buf[:0], "aud-"...)
		b = strconv.AppendInt(b, now.Unix(), 10)
		b = append(b, '-')
		b = strconv.AppendUint(b, h.seq.Add(1), 10)
		entry.ID = string(b)
	}
	if entry.Timestamp == "" {
		entry.Timestamp = h.cachedHMS(now)
	}
	if entry.Status == "" {
		entry.Status = "running"
	}
	entry.Args = h.scrub(entry.Args)
	entry.ArgsLen = len(entry.Args)
	entry.Target = h.scrub(entry.Target)
	if entry.Device == "" {
		entry.Device = defaultAuditDevice(entry.SSHProfile)
	}
}

func defaultAuditDevice(sshProfile string) string {
	if sshProfile != "" {
		return sshProfile
	}
	return "local"
}

func (h *Hub) storeAuditLocked(entry AuditEntry) {
	if h.auditCount < maxAuditEntries {
		slot := (h.auditHead + h.auditCount) % maxAuditEntries
		h.audit[slot] = entry
		h.auditIdx[entry.ID] = slot
		h.auditCount++
		return
	}
	slot := h.auditHead
	delete(h.auditIdx, h.audit[slot].ID)
	h.audit[slot] = entry
	h.auditIdx[entry.ID] = slot
	h.auditHead = (h.auditHead + 1) % maxAuditEntries
}

func buildAuditStartFields(e AuditEntry) map[string]string {
	f := map[string]string{
		"mode":   e.Mode,
		"device": e.Device,
	}
	if e.WorkingDir != "" {
		f["cwd"] = e.WorkingDir
	}
	if e.SSHProfile != "" {
		f["ssh_profile"] = e.SSHProfile
	}
	if e.SSHTarget != "" {
		f["ssh_target"] = e.SSHTarget
	}
	if len(e.Paths) > 0 {
		f["paths"] = strings.Join(e.Paths[:min(len(e.Paths), 4)], ", ")
	}
	return f
}

func (h *Hub) UpdateAudit(id string, mutate func(*AuditEntry)) {
	h.mu.Lock()
	slot, ok := h.auditIdx[id]
	if !ok {
		h.mu.Unlock()
		return
	}
	prev := h.audit[slot].Status
	mutate(&h.audit[slot])
	h.audit[slot].Result = h.scrubLocked(h.audit[slot].Result)
	h.audit[slot].ResultLen = len(h.audit[slot].Result)
	h.audit[slot].Error = h.scrubLocked(h.audit[slot].Error)
	PopulateEstimatedTokens(&h.audit[slot].Usage, h.audit[slot].Args, h.audit[slot].Result)
	updated := h.audit[slot]
	if prev != updated.Status && updated.Status != "running" && updated.Status != "waiting_approval" {
		h.recordToolMetricLocked(updated)
		h.recordCumulativeUsage(updated)
	}
	h.mu.Unlock()
	h.version.Add(1)

	if prev != updated.Status {
		h.bumpStatusCounters(updated.Status)
		h.logAuditCompletion(updated)
	}
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_updated", Data: clipForSummary(updated)})
		h.Broadcast(Event{Type: "stats", Data: h.Stats()})
		h.Broadcast(Event{Type: "tool_metrics_changed", Data: h.ListToolMetrics()})
	}
}

func (h *Hub) ClearAudit() {
	h.mu.Lock()
	h.auditHead = 0
	h.auditCount = 0
	clear(h.auditIdx)
	h.mu.Unlock()
	h.version.Add(1)
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_cleared", Data: map[string]bool{"ok": true}})
	}
}

// ClearLogs empties the in-memory diagnostic log ring buffer and notifies subscribers.
func (h *Hub) ClearLogs() {
	h.mu.Lock()
	h.logHead = 0
	h.logCount = 0
	h.mu.Unlock()
	h.version.Add(1)
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "logs_cleared", Data: map[string]bool{"ok": true}})
	}
}

func (h *Hub) ListAudit() []AuditEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]AuditEntry, h.auditCount)
	for i := range h.auditCount {
		idx := (h.auditHead + h.auditCount - 1 - i) % maxAuditEntries
		out[i] = clipForSummary(h.audit[idx])
	}
	return out
}

func (h *Hub) ListLogs() []LogEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	capN := h.logCap
	if capN <= 0 {
		capN = len(h.logs)
	}
	out := make([]LogEntry, h.logCount)
	for i := range h.logCount {
		idx := (h.logHead + h.logCount - 1 - i) % capN
		out[i] = h.logs[idx]
	}
	return out
}

func (h *Hub) ListToolMetrics() []ToolMetric {
	h.mu.RLock()
	out := make([]ToolMetric, 0, len(h.toolMetrics))
	for _, m := range h.toolMetrics {
		cp := *m
		if cp.Calls > 0 {
			cp.AvgMs = cp.totalMs / cp.Calls
		}
		cp.P95Ms = computeP95(m.recentMs[:m.recentLen])
		out = append(out, cp)
	}
	h.mu.RUnlock()
	slices.SortFunc(out, func(a, b ToolMetric) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (h *Hub) Stats() StatsSnapshot {
	calls := h.totalCalls.Load()
	errs := h.totalErrors.Load()
	var errPct float64
	var avgMs int64
	if calls > 0 {
		errPct = float64(int(float64(errs)*1000/float64(calls))) / 10
		avgMs = h.totalLatencyMs.Load() / calls
	}
	actIn := h.actInTokens.Load()
	actOut := h.actOutTokens.Load()
	estIn := h.estInTokens.Load()
	estOut := h.estOutTokens.Load()
	return StatsSnapshot{
		TotalCalls:            calls,
		TotalErrors:           errs,
		TotalBlocked:          h.totalBlocked.Load(),
		TotalDenied:           h.totalDenied.Load(),
		SafetyBlocks:          h.safetyBlocks.Load(),
		UptimeSec:             int64(time.Since(h.startedAt).Seconds()),
		ErrorRatePct:          errPct,
		AvgLatencyMs:          avgMs,
		TotalReqBytes:         h.totalReqBytes.Load(),
		TotalRespBytes:        h.totalRespBytes.Load(),
		TotalTokens:           h.totalTokens.Load(),
		TotalInputTokens:      actIn + estIn,
		TotalOutputTokens:     actOut + estOut,
		ActualInputTokens:     actIn,
		ActualOutputTokens:    actOut,
		EstimatedInputTokens:  estIn,
		EstimatedOutputTokens: estOut,
		TotalCostUSD:          float64(h.totalCostMicro.Load()) / 1e6,
	}
}

func (h *Hub) RecordSafety(ev SafetyEvent) {
	ev.Target = h.scrub(ev.Target)
	ev.Reason = h.scrub(ev.Reason)
	if ev.Timestamp == "" {
		ev.Timestamp = h.cachedHMS(time.Now())
	}
	if ev.Action == "block" {
		h.safetyBlocks.Add(1)
	}
	h.mu.Lock()
	h.safety = append([]SafetyEvent{ev}, h.safety...)
	if len(h.safety) > 100 {
		h.safety = slices.Clone(h.safety[:100])
	}
	h.mu.Unlock()
	h.version.Add(1)
	h.Log(LevelWarn, "SAFE", "[%s] tool=%s rule=%s target=%s reason=%s",
		strings.ToUpper(ev.Action), ev.Tool, ev.RuleID, Truncate(ev.Target, 80), ev.Reason)
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "safety_event", Data: ev})
		h.Broadcast(Event{Type: "stats", Data: h.Stats()})
	}
}

func (h *Hub) ListSafety() []SafetyEvent {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.safety) == 0 {
		return []SafetyEvent{}
	}
	return slices.Clone(h.safety)
}

func (h *Hub) recordToolMetricLocked(u AuditEntry) {
	ms := u.DurationMs
	bytes := int64(u.Usage.ReqBytes + u.Usage.RespBytes)
	m, ok := h.toolMetrics[u.Tool]
	if !ok {
		m = &ToolMetric{Name: u.Tool, MinMs: ms}
		h.toolMetrics[u.Tool] = m
	}
	m.Calls++
	m.totalMs += ms
	m.LastMs = ms
	m.TotalBytes += bytes
	actIn, actOut, estIn, estOut := effectiveUsageTokens(u.Usage)
	m.ActualInputTokens += actIn
	m.ActualOutputTokens += actOut
	m.EstimatedInputTokens += estIn
	m.EstimatedOutputTokens += estOut
	m.InputTokens += actIn + estIn
	m.OutputTokens += actOut + estOut
	if m.Calls == 1 || ms < m.MinMs {
		m.MinMs = ms
	}
	if ms > m.MaxMs {
		m.MaxMs = ms
	}
	m.recentMs[m.recentPos] = ms
	m.recentPos = (m.recentPos + 1) % len(m.recentMs)
	if m.recentLen < len(m.recentMs) {
		m.recentLen++
	}
	if u.Status != "allowed" && u.Status != "approved" {
		m.Errors++
	}
}

func (h *Hub) recordCumulativeUsage(u AuditEntry) {
	h.totalLatencyMs.Add(u.DurationMs)
	h.totalReqBytes.Add(int64(u.Usage.ReqBytes))
	h.totalRespBytes.Add(int64(u.Usage.RespBytes))
	actIn, actOut, estIn, estOut := effectiveUsageTokens(u.Usage)
	h.actInTokens.Add(actIn)
	h.actOutTokens.Add(actOut)
	h.estInTokens.Add(estIn)
	h.estOutTokens.Add(estOut)
	if u.Usage.TotalTokens != nil {
		h.totalTokens.Add(*u.Usage.TotalTokens)
	} else if actIn > 0 || actOut > 0 {
		h.totalTokens.Add(actIn + actOut)
	}
	if u.Usage.CostUSD != nil {
		h.totalCostMicro.Add(int64(*u.Usage.CostUSD * 1e6))
	}
}

func computeP95(samples []int64) int64 {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := (len(cp)*95 + 99) / 100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func (h *Hub) bumpStatusCounters(status string) {
	switch status {
	case "error", "timeout", "cancelled":
		h.totalErrors.Add(1)
	case "blocked_readonly", "blocked_jail":
		h.totalBlocked.Add(1)
		h.totalErrors.Add(1)
	case "denied":
		h.totalDenied.Add(1)
		h.totalErrors.Add(1)
	}
}

func (h *Hub) logAuditCompletion(u AuditEntry) {
	if !h.auditStatusLoggable(u.Status) {
		return
	}
	lctx := LogContext{
		SessionID:  u.SessionID,
		ClientName: u.ClientName,
		Device:     u.Device,
		Tool:       u.Tool,
		RequestID:  u.ID,
		DurationMs: u.DurationMs,
		Error:      u.Error,
		Fields:     buildAuditDoneFields(u),
	}
	tgt := Truncate(strings.TrimSpace(u.Target), 72)
	switch u.Status {
	case "allowed", "approved":
		suffix := fmt.Sprintf("%dms", u.DurationMs)
		if u.CacheHit {
			suffix += " · cache"
		}
		if u.GateWaitMs > 0 {
			suffix += fmt.Sprintf(" · wait=%dms", u.GateWaitMs)
		}
		h.LogCtx(LevelInfo, "OK", lctx, "✓ %-6s %-8s %s (%s)", u.Tool, u.Device, tgt, suffix)
	case "denied", "timeout":
		h.LogCtx(LevelWarn, "DENY", lctx, "✗ %-6s %-8s [%s] %s (%dms) %s",
			u.Tool, u.Device, u.Status, tgt, u.DurationMs, u.Error)
	case "waiting_approval":
		h.LogCtx(LevelInfo, "GATE", lctx, "… %-6s %-8s waiting approval: %s", u.Tool, u.Device, tgt)
	default:
		h.LogCtx(LevelError, "ERR", lctx, "✗ %-6s %-8s [%s] %s (%dms) %s",
			u.Tool, u.Device, u.Status, tgt, u.DurationMs, u.Error)
	}
}

func buildAuditDoneFields(u AuditEntry) map[string]string {
	f := map[string]string{
		"status": u.Status,
		"device": u.Device,
		"bytes":  fmt.Sprintf("%d/%d", u.Usage.ReqBytes, u.Usage.RespBytes),
	}
	if u.Decision != "" {
		f["decision"] = u.Decision
	}
	if u.WorkingDir != "" {
		f["cwd"] = u.WorkingDir
	}
	if u.SSHProfile != "" {
		f["ssh_profile"] = u.SSHProfile
	}
	if u.Usage.TokenSource != "" {
		actIn, actOut, estIn, estOut := effectiveUsageTokens(u.Usage)
		f["tokens"] = fmt.Sprintf("%d/%d (%s)", actIn+estIn, actOut+estOut, u.Usage.TokenSource)
	}
	return f
}

func (h *Hub) auditStatusLoggable(status string) bool {
	cur := Level(h.level.Load())
	switch status {
	case "allowed", "approved", "waiting_approval":
		return LevelInfo >= cur
	case "denied", "timeout":
		return LevelWarn >= cur
	default:
		return LevelError >= cur
	}
}

func Truncate(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "\n...[truncated]"
}

func parseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace":
		return LevelTrace
	case "debug":
		return LevelDebug
	case "warn":
		return LevelWarn
	case "error":
		return LevelError
	default:
		return LevelInfo
	}
}

func levelName(l Level) string {
	switch l {
	case LevelTrace:
		return "trace"
	case LevelDebug:
		return "debug"
	case LevelWarn:
		return "warn"
	case LevelError:
		return "error"
	default:
		return "info"
	}
}

func levelColor(l string) string {
	switch l {
	case "trace":
		return "90"
	case "debug":
		return "36"
	case "warn":
		return "33"
	case "error":
		return "31"
	default:
		return "32"
	}
}

func isTTY(f *os.File) bool {
	if _, noColor := os.LookupEnv("NO_COLOR"); noColor {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	st, err := f.Stat()
	return err == nil && (st.Mode()&os.ModeCharDevice) != 0
}
