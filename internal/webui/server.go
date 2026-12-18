package webui

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/auth"
	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/execx"
	"cleanrelay/internal/gate"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/mcpserver"
	"cleanrelay/internal/netinfo"
	"cleanrelay/internal/safety"
	"cleanrelay/internal/security"
	"cleanrelay/internal/sysinfo"
	"cleanrelay/internal/telemetry"
	"cleanrelay/internal/tunnel"
)

//go:embed all:dist
var distFS embed.FS

var (
	hdrXFrameDeny    = []string{"DENY"}
	hdrNoSniff       = []string{"nosniff"}
	hdrNoReferrer    = []string{"no-referrer"}
	hdrAdminCSP      = []string{"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self' ws: wss:"}
	hdrCORSOrigin    = []string{"*"}
	hdrCORSMethods   = []string{"GET, POST, OPTIONS, DELETE, HEAD"}
	hdrCORSHeaders   = []string{"Content-Type, Authorization, Mcp-Session-Id, x-cleanrelay-token, x-web2pc-token, MCP-Protocol-Version"}
	hdrCORSExpose    = []string{"Mcp-Session-Id"}
	hdrCORSMaxAge    = []string{"86400"}
	respNotFoundJSON = []byte("{\"error\":\"not found\"}\n")
	respUnauthJSON   = []byte("{\"error\":\"unauthorized\"}\n")
	hdrKeyPNA        = http.CanonicalHeaderKey("Access-Control-Request-Private-Network")
	hdrKeySecFetch   = http.CanonicalHeaderKey("Sec-Fetch-Site")
	hdrKeyAdmin      = http.CanonicalHeaderKey("X-Web2Pc-Admin")
	hdrKeyAcceptEnc  = http.CanonicalHeaderKey("Accept-Encoding")
	hdrTunnelKeys    = []string{
		http.CanonicalHeaderKey("Cf-Connecting-Ip"),
		http.CanonicalHeaderKey("Cf-Ray"),
		http.CanonicalHeaderKey("X-Forwarded-For"),
		http.CanonicalHeaderKey("X-Forwarded-Host"),
		http.CanonicalHeaderKey("Forwarded"),
		http.CanonicalHeaderKey("Tailscale-Funnel-Request"),
	}
	tailscaleV4Prefix = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleV6Prefix = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

type cachedLANPrefixes struct {
	exp      time.Time
	prefixes []netip.Prefix
}

type cachedStateSnap struct {
	key    stateCacheKey
	ver    string
	verHdr []string
	at     time.Time
	raw    []byte
	rawLen []string
	gzOnce sync.Once
	gz     []byte
	gzLen  []string
}

func (snap *cachedStateSnap) gzipPayload() ([]byte, []string) {
	snap.gzOnce.Do(func() {
		gz := compressGzipFast(snap.raw)
		if len(gz) > 0 {
			snap.gz = gz
			snap.gzLen = []string{strconv.Itoa(len(gz))}
		}
	})
	return snap.gz, snap.gzLen
}

type Server struct {
	port         int
	loopV4Port   string
	loopHostPort string
	loopV6Port   string
	store        *config.Store
	hub          *telemetry.Hub
	cache        *cache.WorkspaceCache
	gate         *gate.Manager
	exec         *execx.Manager
	tunnel       *tunnel.Manager
	auth         *auth.Manager
	mcp          *mcpserver.Server
	safety       *safety.Evaluator
	sys          *sysinfo.Collector
	redactor     *security.Redactor
	history      *history.Store
	inbox        *inbox.Queue
	lan          bool
	stdio        bool
	pprofOn      bool
	publicURL    string
	publicHost   string
	access       netinfo.AccessInfo
	restart      func()
	restarting   atomic.Bool
	picking      atomic.Bool
	series       seriesRing

	lanNetsMu sync.Mutex
	lanCache  atomic.Pointer[cachedLANPrefixes]

	uiVer           atomic.Uint64
	stateBuildMu    sync.Mutex
	stateRefreshing atomic.Bool
	stateCache      atomic.Pointer[cachedStateSnap]
}

const stateCacheTTL = 250 * time.Millisecond

type stateCacheKey struct {
	hubVer      uint64
	storeVer    uint64
	inboxVer    uint64
	uiVer       uint64
	histEntries int64
	tunnelStat  string
	tunnelURL   string
}

// SetRedactor attaches the shared secret redactor synced on token rotation.
func (s *Server) SetRedactor(r *security.Redactor) { s.redactor = r }

// SetHistory attaches the persistent SQLite history store for /api/history/*.
func (s *Server) SetHistory(h *history.Store) { s.history = h }

// SetInbox attaches the live user guidance queue for /api/inbox*.
func (s *Server) SetInbox(q *inbox.Queue) { s.inbox = q }

// SetLAN enables dual-stack private-LAN access to the WebUI dashboard.
func (s *Server) SetLAN(enabled bool) { s.lan = enabled }

// SetStdio records whether stdio MCP transport is active alongside HTTP.
func (s *Server) SetStdio(enabled bool) { s.stdio = enabled }

// SetPprof enables opt-in local-only /debug/pprof/* handlers (stealth 404 over tunnels).
func (s *Server) SetPprof(enabled bool) { s.pprofOn = enabled }

// SetAccess stores discovered dual-stack and LAN access URLs for /api/state.
func (s *Server) SetAccess(info netinfo.AccessInfo) { s.access = info }

// SetPublicURL pins an external HTTPS base URL (such as a Tailscale Funnel URL).
func (s *Server) SetPublicURL(raw string) {
	s.publicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	s.publicHost = extractURLHost(s.publicURL)
}

func NewServer(
	port int,
	store *config.Store,
	hub *telemetry.Hub,
	c *cache.WorkspaceCache,
	gm *gate.Manager,
	em *execx.Manager,
	tm *tunnel.Manager,
	am *auth.Manager,
	ms *mcpserver.Server,
	eval *safety.Evaluator,
	sysCol *sysinfo.Collector,
) *Server {
	p := strconv.Itoa(port)
	return &Server{
		port: port, loopV4Port: "127.0.0.1:" + p, loopHostPort: "localhost:" + p, loopV6Port: "[::1]:" + p,
		store: store, hub: hub, cache: c,
		gate: gm, exec: em, tunnel: tm, auth: am, mcp: ms, safety: eval, sys: sysCol,
	}
}

// StartTelemetryLoop broadcasts a single shared 2s live_tick only while dashboard tabs are connected.
// Sleeps with zero timer wakeups when no subscribers are active (battery/mobile friendly).
func (s *Server) StartTelemetryLoop(ctx context.Context) {
	for {
		if !s.hub.WaitForSubscribers(ctx) {
			return
		}
		if !s.runActiveTelemetryTicks(ctx) {
			return
		}
	}
}

func (s *Server) runActiveTelemetryTicks(ctx context.Context) bool {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
			if !s.hub.HasSubscribers() {
				return true
			}
			s.hub.Broadcast(telemetry.Event{Type: "live_tick", Data: s.liveSnapshot()})
		}
	}
}

func (s *Server) BaseURL(r *http.Request) string {
	if reqURL := s.requestPublicBaseURL(r); reqURL != "" {
		return reqURL
	}
	if s.publicURL != "" {
		return s.publicURL
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		return pub
	}
	if r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return fmt.Sprintf("http://127.0.0.1:%d", s.port)
}

func (s *Server) requestPublicBaseURL(r *http.Request) string {
	host := extractRequestHost(r)
	if host == "" || s.isLoopbackHost(host) {
		return ""
	}
	if matchesURLHost(s.publicURL, host) {
		return s.publicURL
	}
	if isTailscaleHost(host) {
		return "https://" + host
	}
	if pub := s.tunnel.State().PublicURL; matchesURLHost(pub, host) {
		return pub
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return "https://" + host
	}
	return ""
}

func extractRequestHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	if h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); h != "" {
		return h
	}
	return strings.TrimSpace(r.Host)
}

func matchesURLHost(rawURL, host string) bool {
	if rawURL == "" {
		return false
	}
	return strings.EqualFold(host, extractURLHost(rawURL))
}

func extractURLHost(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if slash := strings.IndexByte(s, '/'); slash >= 0 {
		s = s[:slash]
	}
	return s
}

func isTailscaleHost(host string) bool {
	h := host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		h = parsed
	}
	h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
	return strings.HasSuffix(h, ".ts.net") && len(h) > len(".ts.net")
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.RegisterRoutes(mux)

	subDist, _ := fs.Sub(distFS, "dist")
	assetServer := http.FileServer(http.FS(subDist))

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		assetServer.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /favicon.svg", assetServer.ServeHTTP)

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/events", s.handleSSE)
	mux.HandleFunc("POST /api/mode", s.handleSetMode)
	mux.HandleFunc("POST /api/settings", s.handleSettings)
	mux.HandleFunc("POST /api/token/rotate", s.handleRotateToken)
	mux.HandleFunc("GET /api/config/ini", s.handleConfigINI)
	mux.HandleFunc("POST /api/instructions", s.handleSetInstructions)
	mux.HandleFunc("GET /api/ssh/profiles", s.handleListSSHProfiles)
	mux.HandleFunc("POST /api/ssh/profiles", s.handleUpsertSSHProfile)
	mux.HandleFunc("PUT /api/ssh/profiles/{name}", s.handleUpsertSSHProfile)
	mux.HandleFunc("DELETE /api/ssh/profiles/{name}", s.handleDeleteSSHProfile)
	mux.HandleFunc("POST /api/ssh/profiles/{name}/test", s.handleTestNamedSSHProfile)
	mux.HandleFunc("POST /api/ssh/profiles/{name}/trust", s.handleTrustNamedSSHProfile)
	mux.HandleFunc("POST /api/ssh/test", s.handleTestSSHProfile)
	mux.HandleFunc("POST /api/ssh/trust", s.handleTrustSSHHost)
	mux.HandleFunc("GET /api/history/sessions", s.handleHistorySessions)
	mux.HandleFunc("GET /api/history/recent", s.handleHistoryRecent)
	mux.HandleFunc("GET /api/history/search", s.handleHistorySearch)
	mux.HandleFunc("GET /api/history/entry/{id}", s.handleHistoryEntry)
	mux.HandleFunc("GET /api/history/stats", s.handleHistoryStats)
	mux.HandleFunc("GET /api/history/export", s.handleHistoryExport)
	mux.HandleFunc("GET /api/history/inbox", s.handleHistoryInbox)
	mux.HandleFunc("GET /api/inbox", s.handleGetInbox)
	mux.HandleFunc("POST /api/inbox", s.handleEnqueueInbox)
	mux.HandleFunc("DELETE /api/inbox/{id}", s.handleDeleteInbox)
	mux.HandleFunc("POST /api/inbox/clear", s.handleClearInbox)
	mux.HandleFunc("POST /api/project", s.handleSetProject)
	mux.HandleFunc("POST /api/pick-folder", s.handlePickFolder)
	mux.HandleFunc("POST /api/service/restart", s.handleServiceRestart)
	mux.HandleFunc("POST /api/tunnel/restart", s.handleRestartTunnel)
	mux.HandleFunc("POST /api/cache/refresh", s.handleRefreshCache)
	mux.HandleFunc("POST /api/cache/clear", s.handleClearCache)
	mux.HandleFunc("GET /api/cache/targets", s.handleCacheTargets)
	mux.HandleFunc("POST /api/cache/target/config", s.handleCacheTargetConfig)
	mux.HandleFunc("POST /api/cache/target/refresh", s.handleCacheTargetRefresh)
	mux.HandleFunc("POST /api/cache/target/clear", s.handleCacheTargetClear)
	mux.HandleFunc("POST /api/cache/pick-path", s.handlePickCachePath)
	mux.HandleFunc("POST /api/approvals/{id}", s.handleApproval)
	mux.HandleFunc("DELETE /api/approvals/rules/{id}", s.handleDeleteApprovalRule)
	mux.HandleFunc("POST /api/approvals/rules/clear", s.handleClearApprovalRules)
	mux.HandleFunc("POST /api/sessions/start", s.handleStartSession)
	mux.HandleFunc("POST /api/sessions/kill", s.handleKillSession)
	mux.HandleFunc("POST /api/sessions/remove", s.handleRemoveSession)
	mux.HandleFunc("POST /api/sessions/rename", s.handleRenameSession)
	mux.HandleFunc("POST /api/sessions/signal", s.handleSignalSession)
	mux.HandleFunc("POST /api/sessions/resize", s.handleResizeSession)
	mux.HandleFunc("POST /api/sessions/respawn", s.handleRespawnSession)
	mux.HandleFunc("POST /api/sessions/kill-elevated", s.handleKillElevated)
	mux.HandleFunc("GET /api/execs/active", s.handleActiveExecs)
	mux.HandleFunc("POST /api/execs/cancel", s.handleCancelExec)
	mux.HandleFunc("POST /api/clients/refresh-dns", s.handleRefreshClientDNS)
	mux.HandleFunc("GET /api/ws/terminal", s.handleTerminalWS)
	mux.HandleFunc("GET /ws/terminals/{id}", s.handleTerminalWS)
	mux.HandleFunc("GET /api/audit/{id}", s.handleGetAudit)
	mux.HandleFunc("POST /api/audit/clear", s.handleClearAudit)
	mux.HandleFunc("GET /api/logs", s.handleGetLogs)
	mux.HandleFunc("POST /api/logs/clear", s.handleClearLogs)

	if s.pprofOn {
		mux.HandleFunc("GET /debug/pprof/", pprof.Index)
		mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	}

	mux.HandleFunc("/mcp", s.mcp.HandleHTTPMCP)
	mux.HandleFunc("/sse", s.mcp.HandleLegacySSE)
	mux.HandleFunc("/messages", s.mcp.HandleLegacySSE)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathToken := rewritePathToken(r)
		if !s.securityPreflight(w, r) {
			return
		}
		applyCORS(w, r.URL.Path)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !s.authorizeRequest(w, r, pathToken) {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/") {
			s.uiVer.Add(1)
		}
		mux.ServeHTTP(w, r)
	})
}

func rewritePathToken(r *http.Request) string {
	if !strings.HasPrefix(r.URL.Path, "/mcp/") {
		return ""
	}
	rest := strings.TrimPrefix(r.URL.Path, "/mcp/")
	if strings.Contains(rest, "/") || rest == "" {
		return ""
	}
	decoded, err := url.PathUnescape(rest)
	if err != nil {
		return ""
	}
	r.URL.Path = "/mcp"
	return decoded
}

func firstHeaderVal(h http.Header, key string) string {
	if v := h[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (s *Server) securityPreflight(w http.ResponseWriter, r *http.Request) bool {
	if firstHeaderVal(r.Header, hdrKeyPNA) == "true" {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	if !s.hostAllowed(r) {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	if s.isLoopbackHost(r.Host) && r.Method != http.MethodGet && r.Method != http.MethodHead && firstHeaderVal(r.Header, hdrKeySecFetch) == "cross-site" {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	return true
}

func applyCORS(w http.ResponseWriter, p string) {
	if p == "/mcp" || p == "/sse" || p == "/messages" || strings.HasPrefix(p, "/.well-known/") {
		h := w.Header()
		h["Access-Control-Allow-Origin"] = hdrCORSOrigin
		h["Access-Control-Allow-Methods"] = hdrCORSMethods
		h["Access-Control-Allow-Headers"] = hdrCORSHeaders
		h["Access-Control-Expose-Headers"] = hdrCORSExpose
		h["Access-Control-Max-Age"] = hdrCORSMaxAge
	}
}

func isAdminPath(p string) bool {
	return p == "/" || strings.HasPrefix(p, "/assets/") || p == "/favicon.svg" ||
		strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") || strings.HasPrefix(p, "/debug/")
}

func writeStaticJSON(w http.ResponseWriter, code int, body []byte) {
	w.Header()["Content-Type"] = hdrJSONContent
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

func (s *Server) authorizeRequest(w http.ResponseWriter, r *http.Request, pathToken string) bool {
	p := r.URL.Path
	if isAdminPath(p) {
		return s.authorizeAdminAPI(w, r, p)
	}
	if !isPublicPath(p) && !s.auth.Authorized(r, pathToken) {
		if p == "/mcp" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, s.BaseURL(r)))
		}
		writeStaticJSON(w, http.StatusUnauthorized, respUnauthJSON)
		return false
	}
	return true
}

func (s *Server) authorizeAdminAPI(w http.ResponseWriter, r *http.Request, p string) bool {
	if !s.isLocalAdmin(r) {
		writeStaticJSON(w, http.StatusNotFound, respNotFoundJSON)
		return false
	}
	h := w.Header()
	h["X-Frame-Options"] = hdrXFrameDeny
	h["X-Content-Type-Options"] = hdrNoSniff
	h["Referrer-Policy"] = hdrNoReferrer
	h["Content-Security-Policy"] = hdrAdminCSP
	if !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/ws/") {
		return true
	}
	sec := firstHeaderVal(r.Header, hdrKeyAdmin)
	if sec == "" && (p == "/api/events" || p == "/api/ws/terminal" || strings.HasPrefix(p, "/ws/terminals/")) {
		sec = r.URL.Query().Get("admin")
	}
	if !s.auth.CheckAdmin(sec) {
		writeStaticJSON(w, http.StatusUnauthorized, respUnauthJSON)
		return false
	}
	return true
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	raw, err := distFS.ReadFile("dist/index.html")
	if err != nil {
		http.Error(w, "WebUI bundle missing — run 'make web' before building", http.StatusInternalServerError)
		return
	}
	html := strings.ReplaceAll(string(raw), "__WEB2PC_ADMIN__", s.auth.AdminSecret())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(html))
}

type healthResponse struct {
	Status         string                `json:"status"`
	Version        string                `json:"version"`
	Mode           config.PermissionMode `json:"mode"`
	UptimeSec      int64                 `json:"uptime_sec"`
	TunnelStatus   string                `json:"tunnel_status"`
	PublicURL      string                `json:"public_url"`
	MCPSessions    int                   `json:"mcp_sessions"`
	SSESubscribers int64                 `json:"sse_subscribers"`
	Goroutines     int                   `json:"goroutines"`
}

type connectionModesResponse struct {
	Port           int                `json:"port"`
	LoopbackURL    string             `json:"loopback_url"`
	LocalMCPURL    string             `json:"local_mcp_url"`
	LANEnabled     bool               `json:"lan_enabled"`
	LANURL         string             `json:"lan_url"`
	DualStack      bool               `json:"dual_stack"`
	Hostname       string             `json:"hostname"`
	Access         netinfo.AccessInfo `json:"access"`
	StdioEnabled   bool               `json:"stdio_enabled"`
	TunnelProvider string             `json:"tunnel_provider"`
	TunnelMode     string             `json:"tunnel_mode"`
	TunnelStatus   string             `json:"tunnel_status"`
	ConfigINIPath  string             `json:"config_ini_path"`
	SSESubscribers int64              `json:"sse_subscribers"`
}

type stateResponse struct {
	RestartAvailable  bool                       `json:"restart_available"`
	RestartTunnel     string                     `json:"restart_tunnel"`
	StateVer          string                     `json:"state_ver"`
	Version           string                     `json:"version"`
	Settings          config.Settings            `json:"settings"`
	ConnectionModes   connectionModesResponse    `json:"connection_modes"`
	InstructionsChars int                        `json:"instructions_chars"`
	InstructionsErr   string                     `json:"instructions_err"`
	Platform          string                     `json:"platform"`
	HostInfo          sysinfo.Snapshot           `json:"host_info"`
	Runtime           sysinfo.RuntimeStats       `json:"runtime"`
	Timeseries        []TelemetryPoint           `json:"timeseries"`
	Tunnel            tunnel.State               `json:"tunnel"`
	MCPURL            string                     `json:"mcp_url"`
	Stats             telemetry.StatsSnapshot    `json:"stats"`
	HistoryStats      history.Stats              `json:"history_stats"`
	Inbox             inbox.Snapshot             `json:"inbox"`
	Cache             cache.Metrics              `json:"cache"`
	Clients           []telemetry.ClientRecord   `json:"clients"`
	Tools             []mcpserver.ToolDescriptor `json:"tools"`
	ToolMetrics       []telemetry.ToolMetric     `json:"tool_metrics"`
	Sessions          int                        `json:"sessions"`
	Execs             []execx.SessionSnapshot    `json:"execs"`
	ActiveExecs       []execx.ActiveExec         `json:"active_execs"`
	Pending           []gate.PendingRequest      `json:"pending"`
	ApprovalRules     []gate.SessionRule         `json:"approval_rules"`
	Audit             []telemetry.AuditEntry     `json:"audit"`
	SafetyEvents      []telemetry.SafetyEvent    `json:"safety_events"`
	Logs              []telemetry.LogEntry       `json:"logs"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	tun := s.tunnel.State()
	writeJSON(w, http.StatusOK, healthResponse{
		Status:         "ok",
		Version:        mcpserver.ServerVersion,
		Mode:           s.store.Mode(),
		UptimeSec:      s.hub.UptimeSec(),
		TunnelStatus:   tun.Status,
		PublicURL:      s.publicURL,
		MCPSessions:    s.mcp.ActiveSessions(),
		SSESubscribers: s.hub.SubscriberCount(),
		Goroutines:     runtime.NumGoroutine(),
	})
}

func (s *Server) connectionModes() connectionModesResponse {
	tun := s.tunnel.State()
	lanDash := ""
	if s.lan && s.access.PrimaryURL != "" {
		lanDash = s.access.PrimaryURL
	} else if s.lan {
		if host, err := os.Hostname(); err == nil && host != "" {
			lanDash = fmt.Sprintf("http://%s:%d/", host, s.port)
		}
	}
	return connectionModesResponse{
		Port:           s.port,
		LoopbackURL:    fmt.Sprintf("http://127.0.0.1:%d/", s.port),
		LocalMCPURL:    fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", s.port, s.store.Token()),
		LANEnabled:     s.lan,
		LANURL:         lanDash,
		DualStack:      s.access.DualStack,
		Hostname:       s.access.Hostname,
		Access:         s.access,
		StdioEnabled:   s.stdio,
		TunnelProvider: tun.Provider,
		TunnelMode:     tun.Mode,
		TunnelStatus:   tun.Status,
		ConfigINIPath:  s.store.ConfigINIPath(),
		SSESubscribers: s.hub.SubscriberCount(),
	}
}

func (k stateCacheKey) tag() string {
	var buf [96]byte
	b := strconv.AppendUint(buf[:0], k.hubVer, 10)
	b = append(b, '-')
	b = strconv.AppendUint(b, k.storeVer, 10)
	b = append(b, '-')
	b = strconv.AppendUint(b, k.inboxVer, 10)
	b = append(b, '-')
	b = strconv.AppendUint(b, k.uiVer, 10)
	b = append(b, '-')
	b = strconv.AppendInt(b, k.histEntries, 10)
	b = append(b, '-')
	b = append(b, k.tunnelStat...)
	return string(b)
}

func (s *Server) currentStateCacheKey(tun tunnel.State, histStats history.Stats) stateCacheKey {
	return stateCacheKey{
		hubVer:      s.hub.Version(),
		storeVer:    s.store.Version(),
		inboxVer:    s.inbox.Version(),
		uiVer:       s.uiVer.Load(),
		histEntries: histStats.TotalEntries,
		tunnelStat:  tun.Status,
		tunnelURL:   tun.PublicURL,
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	tun := s.tunnel.State()
	var histStats history.Stats
	if s.history != nil {
		histStats = s.history.Stats()
	}
	key := s.currentStateCacheKey(tun, histStats)
	sinceVer := extractSinceVer(r.URL.RawQuery)
	wantsGzip := !isLoopbackRemote(r.RemoteAddr) && strings.Contains(firstHeaderVal(r.Header, hdrKeyAcceptEnc), "gzip")
	if s.serveCachedState(w, key, sinceVer, wantsGzip, tun, histStats) {
		return
	}
	ver := key.tag()
	w.Header()["X-State-Ver"] = []string{ver}
	if sinceVer != "" && sinceVer == ver {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	snap, err := s.rebuildStateSingleflight(key, ver, tun, histStats)
	if err != nil {
		http.Error(w, `{"error":"encode failed"}`, http.StatusInternalServerError)
		return
	}
	writeStateSnap(w, snap, wantsGzip)
}

func (s *Server) serveCachedState(w http.ResponseWriter, key stateCacheKey, sinceVer string, wantsGzip bool, tun tunnel.State, histStats history.Stats) bool {
	snap, stale := s.getCachedState(key)
	if snap == nil {
		return false
	}
	if stale && s.stateRefreshing.CompareAndSwap(false, true) {
		go s.refreshStateAsync(key, snap.ver, tun, histStats)
	}
	w.Header()["X-State-Ver"] = snap.verHdr
	if sinceVer != "" && sinceVer == snap.ver {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	writeStateSnap(w, snap, wantsGzip)
	return true
}

func extractSinceVer(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	if strings.HasPrefix(rawQuery, "since_ver=") && strings.IndexByte(rawQuery, '&') < 0 && strings.IndexByte(rawQuery, '%') < 0 {
		return strings.TrimSpace(rawQuery[len("since_ver="):])
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(q.Get("since_ver"))
}

func (s *Server) refreshStateAsync(key stateCacheKey, ver string, tun tunnel.State, histStats history.Stats) {
	defer s.stateRefreshing.Store(false)
	s.stateBuildMu.Lock()
	defer s.stateBuildMu.Unlock()
	if snap, stale := s.getCachedState(key); snap != nil && !stale {
		return
	}
	_, _ = s.buildAndStoreStateLocked(key, ver, tun, histStats)
}

func (s *Server) rebuildStateSingleflight(key stateCacheKey, ver string, tun tunnel.State, histStats history.Stats) (*cachedStateSnap, error) {
	s.stateBuildMu.Lock()
	defer s.stateBuildMu.Unlock()
	if snap, _ := s.getCachedState(key); snap != nil {
		return snap, nil
	}
	return s.buildAndStoreStateLocked(key, ver, tun, histStats)
}

func (s *Server) buildAndStoreStateLocked(key stateCacheKey, ver string, tun tunnel.State, histStats history.Stats) (*cachedStateSnap, error) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(s.buildStateResponse(ver, tun, histStats))
	if err != nil {
		if buf.Cap() <= 1024*1024 {
			jsonBufPool.Put(buf)
		}
		return nil, err
	}
	rawSlice := buf.Bytes()
	if len(rawSlice) > 0 && rawSlice[len(rawSlice)-1] == '\n' {
		rawSlice = rawSlice[:len(rawSlice)-1]
	}
	b := bytes.Clone(rawSlice)
	if buf.Cap() <= 1024*1024 {
		jsonBufPool.Put(buf)
	}
	snap := &cachedStateSnap{
		key:    key,
		ver:    ver,
		verHdr: []string{ver},
		at:     time.Now(),
		raw:    b,
		rawLen: []string{strconv.Itoa(len(b))},
	}
	s.stateCache.Store(snap)
	return snap, nil
}

func (s *Server) getCachedState(key stateCacheKey) (*cachedStateSnap, bool) {
	snap := s.stateCache.Load()
	if snap == nil || snap.key != key {
		return nil, false
	}
	return snap, time.Since(snap.at) >= stateCacheTTL
}

func (s *Server) buildStateResponse(ver string, tun tunnel.State, histStats history.Stats) stateResponse {
	mcpURL := ""
	if s.publicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", s.publicURL, s.store.Token())
	} else if tun.PublicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", tun.PublicURL, s.store.Token())
	}
	combinedInstr, instrErr := s.store.ResolveSystemInstructions()
	hostSnap := s.sys.Snapshot()
	statsSnap := s.hub.Stats()
	rtSnap := sysinfo.ProcessRuntime()
	s.series.Record(
		hostSnap.CPUPct, hostSnap.MemPct, rtSnap.HeapAllocMB, rtSnap.RSSMB,
		rtSnap.Goroutines, hostSnap.DiskReadKBps, hostSnap.DiskWriteKBps, hostSnap.NetRxKBps, hostSnap.NetTxKBps,
		statsSnap.TotalCalls, statsSnap.TotalErrors, statsSnap.AvgLatencyMs,
	)
	inboxSnap := inbox.Snapshot{Messages: []inbox.Message{}}
	if s.inbox != nil {
		inboxSnap = s.inbox.Snapshot()
	}
	return stateResponse{
		RestartAvailable: s.restart != nil, RestartTunnel: restartProvider(s.publicURL, tun),
		StateVer:          ver,
		Version:           mcpserver.ServerVersion,
		Settings:          s.store.Redacted(),
		ConnectionModes:   s.connectionModes(),
		InstructionsChars: len(combinedInstr),
		InstructionsErr:   instrErr,
		Platform:          runtime.GOOS + "/" + runtime.GOARCH,
		HostInfo:          hostSnap,
		Runtime:           rtSnap,
		Timeseries:        s.series.Snapshot(),
		Tunnel:            tun,
		MCPURL:            mcpURL,
		Stats:             statsSnap,
		HistoryStats:      histStats,
		Inbox:             inboxSnap,
		Cache:             s.cache.Stats(),
		Clients:           s.hub.ListClients(),
		Tools:             s.mcp.Tools(),
		ToolMetrics:       s.hub.ListToolMetrics(),
		Sessions:          s.mcp.ActiveSessions(),
		Execs:             s.exec.List(),
		ActiveExecs:       s.exec.ListActiveExecs(),
		Pending:           s.gate.ListPending(),
		ApprovalRules:     s.gate.ListRules(),
		Audit:             s.hub.ListAudit(),
		SafetyEvents:      s.hub.ListSafety(),
		Logs:              s.hub.ListLogs(),
	}
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.hub.Subscribe()
	defer unsub()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	fmt.Fprintf(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			s.writeSSEEvent(w, flusher, ev.Type, ev.Data)
		}
	}
}

func (s *Server) liveSnapshot() map[string]any {
	hostSnap := s.sys.Snapshot()
	statsSnap := s.hub.Stats()
	rtSnap := sysinfo.ProcessRuntime()
	pt := s.series.Record(
		hostSnap.CPUPct, hostSnap.MemPct, rtSnap.HeapAllocMB, rtSnap.RSSMB,
		rtSnap.Goroutines, hostSnap.DiskReadKBps, hostSnap.DiskWriteKBps, hostSnap.NetRxKBps, hostSnap.NetTxKBps,
		statsSnap.TotalCalls, statsSnap.TotalErrors, statsSnap.AvgLatencyMs,
	)
	out := map[string]any{
		"host_info":       hostSnap,
		"runtime":         rtSnap,
		"sample":          pt,
		"stats":           statsSnap,
		"cache":           s.cache.Stats(),
		"sessions":        s.mcp.ActiveSessions(),
		"sse_subscribers": s.hub.SubscriberCount(),
	}
	if s.history != nil {
		out["history_stats"] = s.history.Stats()
	}
	return out
}

// BroadcastSettings pushes an incremental settings_changed SSE payload to connected dashboards.
func (s *Server) BroadcastSettings() {
	if !s.hub.HasSubscribers() {
		return
	}
	combined, fileErr := s.store.ResolveSystemInstructions()
	s.hub.Broadcast(telemetry.Event{
		Type: "settings_changed",
		Data: map[string]any{
			"settings":           s.store.Redacted(),
			"connection_modes":   s.connectionModes(),
			"mcp_url":            s.currentMCPURL(),
			"instructions_chars": len(combined),
			"instructions_err":   fileErr,
		},
	})
}

func (s *Server) writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, evType string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, b)
	flusher.Flush()
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode config.PermissionMode `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetMode(body.Mode); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.hub.Log(telemetry.LevelInfo, "SYS", "Permission mode switched -> %s", s.store.Mode())
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FolderJail         *bool          `json:"folder_jail"`
		AllowSudo          *bool          `json:"allow_sudo"`
		ProtectDataDir     *bool          `json:"protect_data_dir"`
		LogLevel           string         `json:"log_level"`
		LogMaxEntries      *int           `json:"log_max_entries"`
		Safety             *safety.Policy `json:"safety"`
		ApprovalTimeoutSec *int           `json:"approval_timeout_sec"`
		MaxConcurrency     *int           `json:"max_concurrency"`
		MaxOutputChars     *int           `json:"max_output_chars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	s.applyToggleSettings(body.FolderJail, body.AllowSudo, body.ProtectDataDir, body.Safety)
	if body.LogLevel != "" {
		if err := s.store.SetLogLevel(body.LogLevel); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.hub.SetLevel(body.LogLevel)
	}
	if body.LogMaxEntries != nil {
		if err := s.store.SetLogMaxEntries(*body.LogMaxEntries); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.hub.SetMaxLogs(*body.LogMaxEntries)
	}
	if err := s.store.UpdateRuntimeLimits(body.ApprovalTimeoutSec, body.MaxConcurrency, body.MaxOutputChars); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) applyToggleSettings(jail, sudo, protect *bool, pol *safety.Policy) {
	if jail != nil {
		s.store.SetFolderJail(*jail)
	}
	if sudo != nil {
		s.store.SetAllowSudo(*sudo)
		s.hub.Log(telemetry.LevelWarn, "SEC", "allow_sudo switched -> %v", *sudo)
	}
	if protect != nil {
		s.store.SetProtectDataDir(*protect)
	}
	if pol != nil {
		s.store.SetSafetyPolicy(*pol)
		if s.safety != nil {
			s.safety.SetPolicy(*pol)
		}
	}
}

func (s *Server) handleRotateToken(w http.ResponseWriter, _ *http.Request) {
	tok, err := s.store.RotateToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.auth.SetMasterToken(tok)
	revoked := s.auth.RevokeAllTokens()
	if s.redactor != nil {
		s.redactor.Update(s.store.Secrets())
	}
	s.hub.Log(telemetry.LevelWarn, "SEC", "Master MCP token rotated (revoked %d OAuth token(s))", revoked)
	mcpURL := s.currentMCPURL()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "rotated",
		"mcp_url":       mcpURL,
		"local_mcp_url": fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", s.port, tok),
	})
}

func (s *Server) handleConfigINI(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"path": s.store.ConfigINIPath(),
		"ini":  s.store.DumpINI(),
	})
}

func (s *Server) currentMCPURL() string {
	tok := s.store.Token()
	if s.publicURL != "" {
		return fmt.Sprintf("%s/mcp/%s", s.publicURL, tok)
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		return fmt.Sprintf("%s/mcp/%s", pub, tok)
	}
	return ""
}

func (s *Server) handleSetProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetProject(body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := s.store.ProjectRoot()
	_ = s.cache.StartWatcher(root)
	go func() {
		s.cache.RefreshAll(root, true)
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}()
	s.hub.Log(telemetry.LevelInfo, "SYS", "Workspace switched -> %s", root)
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if !s.picking.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "busy"})
		return
	}
	defer s.picking.Store(false)

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	picked, err := pickNativeFolder(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "error": err.Error()})
		return
	}
	if err := s.store.SetProject(picked); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := s.store.ProjectRoot()
	_ = s.cache.StartWatcher(root)
	go func() {
		s.cache.RefreshAll(root, true)
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "settings": s.store.Redacted()})
}

func (s *Server) handleRefreshCache(w http.ResponseWriter, _ *http.Request) {
	s.SyncCacheTargets(false)
	s.cache.RefreshLocalRoots(toWatchRoots(s.store.EffectiveLocalIndexedPaths()), true)
	m := s.cache.Stats()
	s.hub.Log(telemetry.LevelInfo, "CACH", "Manual cache refresh (%d files, %d KB)", m.FilesCached, m.BytesUsed/1024)
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) handleClearCache(w http.ResponseWriter, _ *http.Request) {
	s.cache.RefreshLocalRoots(toWatchRoots(s.store.EffectiveLocalIndexedPaths()), false)
	m := s.cache.Stats()
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) handleApproval(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var dec gate.Decision
	if err := json.NewDecoder(r.Body).Decode(&dec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.gate.Decide(id, dec); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if dec.Remember {
		s.hub.Broadcast(telemetry.Event{Type: "approval_rules_changed", Data: s.gate.ListRules()})
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDeleteApprovalRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.gate.DeleteRule(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
		return
	}
	rules := s.gate.ListRules()
	s.hub.Broadcast(telemetry.Event{Type: "approval_rules_changed", Data: rules})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "rules": rules})
}

func (s *Server) handleClearApprovalRules(w http.ResponseWriter, _ *http.Request) {
	removed := s.gate.ClearRules()
	empty := []gate.SessionRule{}
	s.hub.Broadcast(telemetry.Event{Type: "approval_rules_changed", Data: empty})
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "rules": empty})
}

func (s *Server) handleKillSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.exec.Kill(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (s *Server) handleGetAudit(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	entry, ok := s.hub.GetAudit(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "audit entry not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": entry})
}

type logsResponse struct {
	Logs       []telemetry.LogEntry `json:"logs"`
	Level      string               `json:"level"`
	MaxEntries int                  `json:"max_entries"`
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	level, comp, dev, sid, tool, qStr, limit := parseLogFilterQuery(r.URL.RawQuery)
	entries := s.hub.FilterLogs(level, comp, dev, sid, tool, qStr, limit)
	writeJSON(w, http.StatusOK, logsResponse{
		Logs:       entries,
		Level:      s.hub.Level(),
		MaxEntries: s.hub.MaxLogs(),
	})
}

func parseLogFilterQuery(raw string) (level, comp, dev, sid, tool, qStr string, limit int) {
	limit = 500
	if raw == "" {
		return
	}
	if strings.IndexByte(raw, '%') >= 0 || strings.IndexByte(raw, '+') >= 0 {
		q, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		return q.Get("level"), q.Get("component"), q.Get("device"), q.Get("session_id"), q.Get("tool"), q.Get("q"), parseQueryIntFromValues(q, "limit", 500)
	}
	rest := raw
	for rest != "" {
		var pair string
		pair, rest, _ = strings.Cut(rest, "&")
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		assignLogQueryField(k, v, &level, &comp, &dev, &sid, &tool, &qStr, &limit)
	}
	return
}

func assignLogQueryField(k, v string, level, comp, dev, sid, tool, qStr *string, limit *int) {
	switch k {
	case "level":
		*level = v
	case "component":
		*comp = v
	case "device":
		*dev = v
	case "session_id":
		*sid = v
	case "tool":
		*tool = v
	case "q":
		*qStr = v
	case "limit":
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			*limit = n
		}
	}
}

func (s *Server) handleClearAudit(w http.ResponseWriter, _ *http.Request) {
	s.hub.ClearAudit()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) handleClearLogs(w http.ResponseWriter, _ *http.Request) {
	s.hub.ClearLogs()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) isLoopbackHost(host string) bool {
	return host == s.loopV4Port || host == s.loopHostPort || host == s.loopV6Port ||
		host == "127.0.0.1" || host == "localhost" || host == "[::1]" ||
		strings.EqualFold(host, s.loopHostPort) || strings.EqualFold(host, "localhost")
}

func (s *Server) isLocalAdmin(r *http.Request) bool {
	if s.store.BlockAdminOnTunnels() {
		for _, hdr := range hdrTunnelKeys {
			if firstHeaderVal(r.Header, hdr) != "" {
				return false
			}
		}
	}
	if s.lan {
		if isDirectTailnetRemote(r.RemoteAddr) && validNonEmptyHost(r.Host) {
			return true
		}
		return s.isLANHost(r.Host) && s.isLANRemote(r.RemoteAddr)
	}
	return s.isLoopbackHost(r.Host) && isLoopbackRemote(r.RemoteAddr)
}

func validNonEmptyHost(host string) bool {
	return host != "" && !strings.ContainsAny(host, " \t/\\")
}

func isTailnetAddr(addr netip.Addr) bool {
	return tailscaleV4Prefix.Contains(addr) || tailscaleV6Prefix.Contains(addr)
}

func isDirectTailnetRemote(remoteAddr string) bool {
	addr, ok := parseRemoteAddr(remoteAddr)
	return ok && isTailnetAddr(addr)
}

func (s *Server) isLANHost(host string) bool {
	if s.isLoopbackHost(host) {
		return true
	}
	if isTailscaleHost(host) {
		return false
	}
	if s.publicHost != "" && strings.EqualFold(host, s.publicHost) {
		return false
	}
	if matchesURLHost(s.tunnel.State().PublicURL, host) {
		return false
	}
	return host != "" && !strings.ContainsAny(host, " \t/\\")
}

func isLoopbackRemote(remoteAddr string) bool {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	if addr, err := netip.ParseAddr(remoteAddr); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func (s *Server) isLANRemote(remoteAddr string) bool {
	addr, ok := parseRemoteAddr(remoteAddr)
	if !ok {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || isTailnetAddr(addr) {
		return true
	}
	return s.inLocalInterfaceSubnet(addr)
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap(), true
	}
	if a, err := netip.ParseAddr(remoteAddr); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}

func (s *Server) inLocalInterfaceSubnet(addr netip.Addr) bool {
	for _, pfx := range s.cachedLocalPrefixes() {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Server) cachedLocalPrefixes() []netip.Prefix {
	now := time.Now()
	if cur := s.lanCache.Load(); cur != nil && now.Before(cur.exp) {
		return cur.prefixes
	}
	s.lanNetsMu.Lock()
	defer s.lanNetsMu.Unlock()
	if cur := s.lanCache.Load(); cur != nil && now.Before(cur.exp) {
		return cur.prefixes
	}
	out, ok := collectLocalInterfacePrefixes()
	if !ok {
		if cur := s.lanCache.Load(); cur != nil {
			return cur.prefixes
		}
		return nil
	}
	s.lanCache.Store(&cachedLANPrefixes{exp: now.Add(15 * time.Second), prefixes: out})
	return out
}

func collectLocalInterfacePrefixes() ([]netip.Prefix, bool) {
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return nil, false
	}
	out := make([]netip.Prefix, 0, len(ifaces))
	for _, ifa := range ifaces {
		ipNet, ok := ifa.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() {
			continue
		}
		if addr, ok := netip.AddrFromSlice(ipNet.IP); ok {
			ones, _ := ipNet.Mask.Size()
			out = append(out, netip.PrefixFrom(addr.Unmap(), ones))
		}
	}
	return out, true
}

func (s *Server) hostAllowed(r *http.Request) bool {
	if s.isLoopbackHost(r.Host) || s.isAllowedTailscaleHost(r) {
		return true
	}
	if (s.publicHost != "" && strings.EqualFold(r.Host, s.publicHost)) || matchesURLHost(s.tunnel.State().PublicURL, r.Host) {
		return true
	}
	if s.store.IsExtraAllowedHost(r.Host, stripHostPort(r.Host)) {
		return true
	}
	return s.lan && s.isLANHost(r.Host)
}

func (s *Server) isAllowedTailscaleHost(r *http.Request) bool {
	if !isTailscaleHost(r.Host) {
		return false
	}
	return isLoopbackRemote(r.RemoteAddr) || (s.lan && isDirectTailnetRemote(r.RemoteAddr))
}

func stripHostPort(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func isPublicPath(p string) bool {
	return p == "/.well-known/oauth-authorization-server" ||
		p == "/.well-known/openid-configuration" ||
		p == "/.well-known/oauth-protected-resource" ||
		strings.HasPrefix(p, "/.well-known/oauth-protected-resource/") ||
		p == "/oauth/register" || p == "/oauth/authorize" || p == "/oauth/token"
}

func pickNativeFolder(ctx context.Context) (string, error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		ps := "Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.FolderBrowserDialog; if ($d.ShowDialog() -eq 'OK') { [Console]::Out.Write($d.SelectedPath) } else { exit 2 }"
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-STA", "-Command", ps)
	case "darwin":
		cmd = exec.CommandContext(ctx, "osascript", "-e", `POSIX path of (choose folder with prompt "Select project folder")`)
	default:
		cmd = exec.CommandContext(ctx, "zenity", "--file-selection", "--directory", "--title=Select project folder")
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

var (
	hdrJSONContent        = []string{"application/json"}
	hdrGzipEncoding       = []string{"gzip"}
	hdrVaryAcceptEncoding = []string{"Accept-Encoding"}
	jsonBufPool           = sync.Pool{
		New: func() any { return bytes.NewBuffer(make([]byte, 0, 8192)) },
	}
	gzipWriterPool = sync.Pool{
		New: func() any {
			zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
			return zw
		},
	}
)

func compressGzipFast(raw []byte) []byte {
	if len(raw) < 1024 {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) / 3)
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(&buf)
	_, err := zw.Write(raw)
	closeErr := zw.Close()
	gzipWriterPool.Put(zw)
	if err != nil || closeErr != nil || buf.Len() >= len(raw) {
		return nil
	}
	return buf.Bytes()
}

func writeStateSnap(w http.ResponseWriter, snap *cachedStateSnap, wantsGzip bool) {
	h := w.Header()
	h["Content-Type"] = hdrJSONContent
	h["Vary"] = hdrVaryAcceptEncoding
	if wantsGzip {
		if gz, gzLen := snap.gzipPayload(); len(gz) > 0 {
			h["Content-Encoding"] = hdrGzipEncoding
			h["Content-Length"] = gzLen
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(gz)
			return
		}
	}
	h["Content-Length"] = snap.rawLen
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(snap.raw)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if buf.Cap() <= 1024*1024 {
			jsonBufPool.Put(buf)
		}
		http.Error(w, `{"error":"encode failed"}`, http.StatusInternalServerError)
		return
	}
	b := buf.Bytes()
	h := w.Header()
	h["Content-Type"] = hdrJSONContent
	if code == http.StatusOK && len(b) <= 2048 {
		_, _ = w.Write(b)
	} else {
		h["Content-Length"] = []string{strconv.Itoa(len(b))}
		w.WriteHeader(code)
		_, _ = w.Write(b)
	}
	if buf.Cap() <= 1024*1024 {
		jsonBufPool.Put(buf)
	}
}
