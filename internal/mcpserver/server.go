package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"cleanrelay/internal/auth"
	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/execx"
	"cleanrelay/internal/fsops"
	"cleanrelay/internal/gate"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/safety"
	"cleanrelay/internal/scheduler"
	"cleanrelay/internal/security"
	"cleanrelay/internal/sysinfo"
	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ServerName    = "cleanrelay"
	ServerVersion = "4.0.0"
	sessionTTL    = 30 * time.Minute
)

type ToolDescriptor struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Mode        string `json:"mode"`
}

type readInput struct {
	telemetry.CallInfo
	Target   string   `json:"target,omitempty" jsonschema:"Execution target: 'local' (default) or saved SSH profile name"`
	Path     string   `json:"path,omitempty" jsonschema:"File, dir, or https:// URL (default '.')"`
	Paths    []string `json:"paths,omitempty" jsonschema:"Batch read multiple paths concurrently in one call"`
	Start    int      `json:"start,omitempty" jsonschema:"1-based start line"`
	End      int      `json:"end,omitempty" jsonschema:"1-based end line"`
	Numbered *bool    `json:"numbered,omitempty" jsonschema:"Prefix line numbers (default true)"`
	Tree     bool     `json:"tree,omitempty" jsonschema:"Render directory tree"`
	Depth    int      `json:"depth,omitempty" jsonschema:"Tree max depth (default 4)"`
	Info     bool     `json:"info,omitempty" jsonschema:"Return metadata & SHA-256"`
	DiffWith string   `json:"diff_with,omitempty" jsonschema:"Compare against file path or HEAD"`
	Refresh  bool     `json:"refresh,omitempty" jsonschema:"Bypass cache and reload"`
}

type writeInput struct {
	telemetry.CallInfo
	Target  string           `json:"target,omitempty" jsonschema:"Execution target: 'local' (default) or saved SSH profile name"`
	Path    string           `json:"path,omitempty" jsonschema:"Target file path"`
	Files   []WriteBatchItem `json:"files,omitempty" jsonschema:"Batch write/edit multiple files concurrently in one call"`
	Content *string          `json:"content,omitempty" jsonschema:"Full file content (preferred) or line patch text"`
	Old     string           `json:"old,omitempty" jsonschema:"Exact snippet to replace"`
	New     *string          `json:"new,omitempty" jsonschema:"Replacement snippet"`
	Edits   []fsops.TextEdit `json:"edits,omitempty" jsonschema:"Batch search-and-replace edits"`
	Start   int              `json:"start,omitempty" jsonschema:"1-based start line for patch"`
	End     int              `json:"end,omitempty" jsonschema:"1-based end line (end < start inserts)"`
	Append  bool             `json:"append,omitempty" jsonschema:"Append content to end of file"`
	DryRun  bool             `json:"dry_run,omitempty" jsonschema:"Preview unified diff without writing"`
	Diff    bool             `json:"diff,omitempty" jsonschema:"Include unified diff in write response (default compact JSON ACK)"`
}

type searchInput struct {
	telemetry.CallInfo
	Target        string `json:"target,omitempty" jsonschema:"Execution target: 'local' (default) or saved SSH profile name"`
	Query         string `json:"query" jsonschema:"Text, regex, or filename pattern"`
	Path          string `json:"path,omitempty" jsonschema:"Start dir or file (default '.')"`
	Glob          string `json:"glob,omitempty" jsonschema:"Filename glob filter e.g. '*.go'"`
	Regex         bool   `json:"regex,omitempty" jsonschema:"Treat query as regular expression"`
	CaseSensitive bool   `json:"case_sensitive,omitempty" jsonschema:"Case-sensitive match"`
	NamesOnly     bool   `json:"names_only,omitempty" jsonschema:"Search filenames only"`
	Context       int    `json:"context,omitempty" jsonschema:"Context lines around hits"`
	MaxResults    int    `json:"max_results,omitempty" jsonschema:"Max results (default 200)"`
	Refresh       bool   `json:"refresh,omitempty" jsonschema:"Refresh cached workspace tree"`
}

type manageInput struct {
	telemetry.CallInfo
	Target    string   `json:"target,omitempty" jsonschema:"Execution target: 'local' (default) or saved SSH profile name"`
	Op        string   `json:"op" jsonschema:"mkdir | mv | cp | rm | git | pwd | cd | devices | status | ack | push | pull"`
	Path      string   `json:"path,omitempty" jsonschema:"Target path"`
	Dest      string   `json:"dest,omitempty" jsonschema:"Destination for mv/cp"`
	Recursive bool     `json:"recursive,omitempty" jsonschema:"Recursive rm"`
	Overwrite bool     `json:"overwrite,omitempty" jsonschema:"Overwrite for cp"`
	Args      []string `json:"args,omitempty" jsonschema:"Git arguments for op=git"`
}

type execInput struct {
	telemetry.CallInfo
	Target          string   `json:"target,omitempty" jsonschema:"Execution target: 'local' (default) or saved SSH profile name"`
	Cmd             string   `json:"cmd,omitempty" jsonschema:"Shell command to execute"`
	Cmds            []string `json:"cmds,omitempty" jsonschema:"Batch execute multiple independent shell commands concurrently"`
	Action          string   `json:"action,omitempty" jsonschema:"run (default) | list (in-flight commands) | cancel (stop by id, target, elevated, or all) | kill_elevated"`
	ID              string   `json:"id,omitempty" jsonschema:"Active execution ID for action=cancel"`
	Elevated        bool     `json:"elevated,omitempty" jsonschema:"Run with sudo (requires explicit allow_sudo opt-in) or filter action=cancel to elevated runs"`
	TimeoutSec      int      `json:"timeout,omitempty" jsonschema:"Timeout seconds (default 120, max 600)"`
	Dir             string   `json:"dir,omitempty" jsonschema:"Working directory override"`
	Host            string   `json:"host,omitempty" jsonschema:"Optional ad-hoc SSH target (user@host or host)"`
	Profile         string   `json:"profile,omitempty" jsonschema:"Saved SSH profile name (alias for target)"`
	User            string   `json:"user,omitempty" jsonschema:"SSH username"`
	Port            int      `json:"port,omitempty" jsonschema:"SSH port (default 22)"`
	Password        string   `json:"password,omitempty" jsonschema:"SSH password"`
	KeyPath         string   `json:"key_path,omitempty" jsonschema:"SSH private key path"`
	InsecureHostKey bool     `json:"insecure_host_key,omitempty" jsonschema:"Skip SSH known_hosts check (insecure)"`
}

type Server struct {
	store     *config.Store
	hub       *telemetry.Hub
	cache     *cache.WorkspaceCache
	fs        *fsops.Service
	exec      *execx.Manager
	gate      *gate.Manager
	auth      *auth.Manager
	safety    *safety.Evaluator
	sys       *sysinfo.Collector
	history   *history.Store
	redactor  *security.Redactor
	inbox     *inbox.Queue
	sdk       *mcp.Server
	streamH   http.Handler
	sseH      http.Handler
	toolsList []ToolDescriptor
	pathLock  *scheduler.PathLocker

	sessMu        sync.RWMutex
	sessions      map[string]time.Time
	seenSys       map[string]time.Time
	seenMode      map[string]config.PermissionMode
	seenInstrHash map[string]string
}

type ctxKey string

const (
	remoteCtxKey  ctxKey = "remote_meta"
	sessCtxKey    ctxKey = "session_key"
	inBatchCtxKey ctxKey = "in_batch_step"
)

func New(
	store *config.Store,
	hub *telemetry.Hub,
	c *cache.WorkspaceCache,
	fsSvc *fsops.Service,
	execMgr *execx.Manager,
	gateMgr *gate.Manager,
	authMgr *auth.Manager,
	eval *safety.Evaluator,
	sysCol *sysinfo.Collector,
) *Server {
	s := &Server{
		store:         store,
		hub:           hub,
		cache:         c,
		fs:            fsSvc,
		exec:          execMgr,
		gate:          gateMgr,
		auth:          authMgr,
		safety:        eval,
		sys:           sysCol,
		pathLock:      scheduler.NewPathLocker(),
		sessions:      make(map[string]time.Time),
		seenSys:       make(map[string]time.Time),
		seenMode:      make(map[string]config.PermissionMode),
		seenInstrHash: make(map[string]string),
	}

	opts := &mcp.ServerOptions{
		Instructions: s.buildInstructions(),
		SchemaCache:  mcp.NewSchemaCache(),
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	}
	s.sdk = mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: ServerVersion}, opts)
	s.sdk.AddReceivingMiddleware(s.telemetryMiddleware)
	s.registerTools()
	s.registerResources()

	s.streamH = mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return s.sdk
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	s.sseH = mcp.NewSSEHandler(func(_ *http.Request) *mcp.Server {
		return s.sdk
	}, nil)
	return s
}

// SetHistory attaches the persistent SQLite WAL+FTS5 history store.
func (s *Server) SetHistory(h *history.Store) { s.history = h }

// SetRedactor attaches the shared secret redactor for tool output scrubbing.
func (s *Server) SetRedactor(r *security.Redactor) { s.redactor = r }

// SetInbox attaches the live user guidance queue injected into MCP responses.
func (s *Server) SetInbox(q *inbox.Queue) { s.inbox = q }

func (s *Server) Tools() []ToolDescriptor {
	return slices.Clone(s.toolsList)
}

func (s *Server) ActiveSessions() int {
	cutoff := time.Now().Add(-sessionTTL)
	s.sessMu.RLock()
	n := 0
	for _, ts := range s.sessions {
		if ts.After(cutoff) {
			n++
		}
	}
	s.sessMu.RUnlock()
	return n
}

func (s *Server) ServeStdio(ctx context.Context) error {
	return s.sdk.Run(ctx, &mcp.StdioTransport{})
}

func (s *Server) HandleHTTPMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodHead:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			st := s.store.Get()
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "online",
				"service": ServerName,
				"version": ServerVersion,
				"mode":    st.Mode,
				"tools":   []string{"batch", "exec", "history", "manage", "read", "search", "write"},
			})
			return
		}
		s.serveWithMeta(w, r, "streamable-sse", s.streamH)
	case http.MethodPost:
		if s.tryFastMCPPost(w, r) {
			return
		}
		s.serveWithMeta(w, r, "streamable-http", s.streamH)
	case http.MethodDelete:
		s.serveWithMeta(w, r, "streamable-http", s.streamH)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) HandleLegacySSE(w http.ResponseWriter, r *http.Request) {
	s.serveWithMeta(w, r, "legacy-sse", s.sseH)
}

func (s *Server) serveWithMeta(w http.ResponseWriter, r *http.Request, transport string, h http.Handler) {
	ctx := context.WithValue(r.Context(), remoteCtxKey, s.requestMeta(r, transport))
	h.ServeHTTP(w, r.WithContext(ctx))
}

func (s *Server) telemetryMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		t0 := time.Now()
		meta, _ := ctx.Value(remoteCtxKey).(remoteMeta)
		if meta.transport == "" {
			meta = remoteMeta{remote: "stdio", transport: "stdio", ingress: "Stdio"}
		}
		sid := s.recordSessionMeta(method, req, meta)
		if sid != "" {
			meta.sessionKey = sid
			ctx = context.WithValue(ctx, remoteCtxKey, meta)
		}
		if s.hub.Enabled(telemetry.LevelDebug) {
			s.hub.LogCtx(telemetry.LevelDebug, "MCP", telemetry.LogContext{
				SessionID:  sid,
				ClientName: s.hub.ClientNameForSession(sid),
				Fields:     map[string]string{"method": method, "transport": meta.transport, "remote": meta.remote},
			}, "--> %s transport=%s remote=%s", method, meta.transport, meta.remote)
		}
		res, err := next(ctx, method, req)
		if err != nil {
			if s.hub.Enabled(telemetry.LevelWarn) {
				s.hub.LogCtx(telemetry.LevelWarn, "MCP", telemetry.LogContext{
					SessionID:  sid,
					ClientName: s.hub.ClientNameForSession(sid),
					DurationMs: time.Since(t0).Milliseconds(),
					Error:      err.Error(),
					Fields:     map[string]string{"method": method, "transport": meta.transport, "remote": meta.remote},
				}, "<-- %s error (%dms): %v", method, time.Since(t0).Milliseconds(), err)
			}
		} else if ir, ok := res.(*mcp.InitializeResult); ok {
			ir.Instructions = s.buildInstructions()
		}
		return res, err
	}
}

func (s *Server) recordSessionMeta(method string, req mcp.Request, meta remoteMeta) string {
	sess := req.GetSession()
	if sess == nil {
		return ""
	}
	sid := sess.ID()
	if sid == "" {
		if meta.sessionKey != "" {
			sid = meta.sessionKey
		} else {
			sid = meta.transport + ":" + meta.remote
		}
	}
	now := time.Now()
	firstSeen := s.touchSessionTimestamp(sid, now)

	if ip, ok := req.GetParams().(*mcp.InitializeParams); ok && ip != nil {
		name, ver, proto := "mcp-client", "", ip.ProtocolVersion
		if ip.ClientInfo != nil {
			name = ip.ClientInfo.Name
			ver = ip.ClientInfo.Version
		}
		caps := extractClientCapabilities(ip.Capabilities)
		s.hub.RecordClientMeta(sid, meta.toClientUpdate(name, ver, proto, method, "", caps))
		if s.history != nil {
			_ = s.history.UpsertSession(history.SessionRecord{
				SessionID: sid, ClientName: name, ClientVersion: ver,
				Hostname: meta.remote, InitialCWD: s.store.ProjectRoot(),
			})
		}
		return sid
	}
	s.hub.RecordClientMeta(sid, meta.toClientUpdate("", "", "", method, "", nil))
	if firstSeen && s.history != nil {
		_ = s.history.UpsertSession(history.SessionRecord{
			SessionID: sid, Hostname: meta.remote, InitialCWD: s.store.ProjectRoot(),
		})
	}
	return sid
}

func (s *Server) touchSessionTimestamp(sid string, now time.Time) bool {
	s.sessMu.RLock()
	prev, ok := s.sessions[sid]
	needPrune := len(s.sessions) >= 32
	s.sessMu.RUnlock()
	if ok && !needPrune && now.Sub(prev) < 2*time.Second {
		return false
	}
	s.sessMu.Lock()
	_, existed := s.sessions[sid]
	s.sessions[sid] = now
	s.pruneStaleSessionsLocked(now)
	s.sessMu.Unlock()
	return !existed
}

func (s *Server) pruneStaleSessionsLocked(now time.Time) {
	if len(s.sessions) < 32 {
		return
	}
	cutoff := now.Add(-sessionTTL)
	for k, ts := range s.sessions {
		if ts.Before(cutoff) {
			delete(s.sessions, k)
			delete(s.seenSys, k)
			delete(s.seenMode, k)
			delete(s.seenInstrHash, k)
		}
	}
}

func (s *Server) registerTools() {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(true)}
	wr := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(false)}
	ex := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(true)}

	// Registered in deterministic alphabetical order for LLM prompt-cache stability.
	s.addToolMeta("batch", "Run multi-tool DAG steps concurrently across local and SSH targets with optional depends_on.", "exec")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "batch", Description: "Execute multiple read/write/search/manage/exec/history steps concurrently with optional depends_on.", Annotations: ex},
		func(ctx context.Context, req *mcp.CallToolRequest, in batchInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "batch", in.CallInfo, in, s.handleBatch)
		})

	s.addToolMeta("exec", "Execute local/SSH shell command(s), batch commands, opt-in sudo, and unified active command cancellation.", "exec")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "exec", Description: "Run shell command(s) (cmd or cmds[]) on local or SSH target, or list/cancel active running commands.", Annotations: ex},
		func(ctx context.Context, req *mcp.CallToolRequest, in execInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "exec", in.CallInfo, in, s.handleExec)
		})

	s.addToolMeta("history", "Search and read persistent append-only JSONL execution and guidance history across sessions.", "read")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "history", Description: "Query persistent JSONL tool and guidance history (sessions, recent, search, read, inbox, stats).", Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest, in historyInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "history", in.CallInfo, in, s.handleHistory)
		})

	s.addToolMeta("manage", "Filesystem ops (mkdir, mv, cp, rm), git, workspace pwd/cd, SSH device roster, and server status.", "write")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "manage", Description: "Manage files/dirs (mkdir, mv, cp, rm), git, workspace (pwd, cd), devices, or status on local/SSH target.", Annotations: wr},
		func(ctx context.Context, req *mcp.CallToolRequest, in manageInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "manage", in.CallInfo, in, s.handleManage)
		})

	s.addToolMeta("read", "Read file(s), list dir/tree, inspect info, diff, or fetch https:// URL on local or SSH target.", "read")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "read", Description: "Read file(s) (path or paths[]), list dir/tree, inspect info, diff, or fetch https:// URL on local/SSH target.", Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest, in readInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "read", in.CallInfo, in, s.handleRead)
		})

	s.addToolMeta("search", "Parallel grep/regex content search or filename search across local or SSH target.", "read")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "search", Description: "Parallel grep/regex content search or filename search on local or SSH target.", Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "search", in.CallInfo, in, s.handleSearch)
		})

	s.addToolMeta("write", "Atomic full-file write(s), snippet replace, edits, patch, or append on local or SSH target.", "write")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "write", Description: "Atomic write/edit single (path) or multiple files concurrently (files[]) on local or SSH target.", Annotations: wr},
		func(ctx context.Context, req *mcp.CallToolRequest, in writeInput) (*mcp.CallToolResult, any, error) {
			return invoke(s, withToolRequest(ctx, req), "write", in.CallInfo, in, s.handleWrite)
		})
}

func (s *Server) handleSearch(ctx context.Context, in searchInput) (*mcp.CallToolResult, any, error) {
	var hint resolvedPathHint
	return s.runToolWithHint(ctx, "search", in.Query, in, false, nil, &hint, func() (string, bool, error) {
		if execx.IsRemoteTarget(in.Target) {
			return s.remoteSearchCached(ctx, in)
		}
		p := fsops.SearchParams{
			Query: in.Query, Path: in.Path, Glob: in.Glob, Regex: in.Regex,
			CaseSensitive: in.CaseSensitive, NamesOnly: in.NamesOnly, Context: in.Context,
			MaxResults: in.MaxResults, Refresh: in.Refresh,
		}
		if hint.ok && hint.raw == in.Path {
			out, hits, err := s.fs.SearchResolved(ctx, p, hint.resolved, hint.stat)
			return out, hits > 0, err
		}
		out, hits, err := s.fs.Search(ctx, p)
		return out, hits > 0, err
	})
}

func (s *Server) handleManage(ctx context.Context, in manageInput) (*mcp.CallToolResult, any, error) {
	op := strings.ToLower(strings.TrimSpace(in.Op))
	if op == "devices" {
		return s.runTool(ctx, "manage", "devices", in, false, nil, func() (string, bool, error) {
			out, err := s.handleManageDevices()
			return out, false, err
		})
	}
	if op == "status" {
		return s.runTool(ctx, "manage", "status", in, false, nil, func() (string, bool, error) {
			out, err := s.handleManageStatus()
			return out, false, err
		})
	}
	if op == "ack" {
		return s.runTool(ctx, "manage", "ack "+in.Path, in, false, nil, func() (string, bool, error) {
			return s.handleManageAck(in.Path, in.Dest), false, nil
		})
	}
	if op == "push" || op == "pull" {
		return s.handleManageTransfer(ctx, op, in)
	}
	p := fsops.ManageParams{
		Op: op, Path: in.Path, Dest: in.Dest, Recursive: in.Recursive, Overwrite: in.Overwrite, Args: in.Args,
	}
	mut := s.fs.ManageMutating(op, in.Args...)
	return s.runTool(ctx, "manage", op+" "+in.Path, in, mut,
		func() (string, string, string, error) { return s.fs.PreviewManage(p) },
		func() (string, bool, error) {
			if execx.IsRemoteTarget(in.Target) {
				out, err := s.exec.RemoteManage(ctx, in.Target, op, in.Path, in.Dest, in.Recursive, in.Overwrite, in.Args)
				if err == nil && mut {
					s.cache.InvalidateTarget(in.Target)
				}
				return out, false, err
			}
			if mut {
				unlock := s.pathLock.Lock(s.resolveForSafety(in.Path), s.resolveForSafety(in.Dest))
				defer unlock()
			}
			out, err := s.fs.Manage(ctx, p)
			return out, false, err
		})
}

func (s *Server) registerResources() {
	s.sdk.AddResource(&mcp.Resource{
		URI:      "config://status",
		Name:     "Server Status & Cache Metrics",
		MIMEType: "application/json",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		b, _ := json.Marshal(map[string]any{
			"settings":         s.store.Redacted(),
			"mode_instruction": modeInstruction(s.store.Get().Mode),
			"cache":            s.cache.Stats(),
			"stats":            s.hub.Stats(),
		})
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(b)}},
		}, nil
	})
}

type resolvedPathHint struct {
	raw      string
	resolved string
	stat     os.FileInfo
	ok       bool
}

func (s *Server) runTool(
	ctx context.Context,
	name, target string,
	args any,
	mutating bool,
	previewFn func() (string, string, string, error),
	execFn func() (string, bool, error),
) (*mcp.CallToolResult, any, error) {
	return s.runToolWithHint(ctx, name, target, args, mutating, previewFn, nil, execFn)
}

func (s *Server) runToolWithHint(
	ctx context.Context,
	name, target string,
	args any,
	mutating bool,
	previewFn func() (string, string, string, error),
	hint *resolvedPathHint,
	execFn func() (string, bool, error),
) (*mcp.CallToolResult, any, error) {
	t0 := time.Now()
	mode, maxOutChars, approvalSec, _ := s.store.FastLimits()
	argsStr := marshalArgsForAudit(ctx, args)
	usage := extractUsageFromContext(ctx, len(argsStr))
	info, _ := ctx.Value(infoKey).(telemetry.CallInfo)
	if usage.Model == "" && info.ModelID != "unknown" {
		usage.Model = info.ModelID
	}
	sshProf, sshTgt := s.auditSSHMeta(name, args)
	sessID := s.sessionKey(ctx)
	device, workDir, paths := s.extractAuditContext(args)
	auditID := s.hub.StartAudit(telemetry.AuditEntry{
		CallInfo: info, Tool: name, Mode: string(mode), Target: target,
		SessionID: sessID,
		Device:    device, WorkingDir: workDir, Paths: paths,
		SSHProfile: sshProf, SSHTarget: sshTgt, Args: argsStr, Usage: usage,
	})

	gateT0 := time.Now()
	verdict, blocked := s.runSafetyHook(ctx, mode, approvalSec, auditID, name, target, args, argsStr, workDir, mutating, hint, t0)
	if blocked != nil {
		return blocked, nil, nil
	}
	status, gateErr := s.enforceModeGate(ctx, mode, approvalSec, auditID, name, target, args, argsStr, workDir, mutating, verdict.Action == safety.ActionConfirm, previewFn, t0)
	gateWaitMs := time.Since(gateT0).Milliseconds()
	if gateErr != nil {
		return gateErr, nil, nil
	}

	execT0 := time.Now()
	out, cacheHit, err := execFn()
	execMs := time.Since(execT0).Milliseconds()
	if s.hub.HasSubscribers() {
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}
	if err != nil {
		te := classifyError(name, target, err)
		dec := deriveDecision(mode, "error", verdict)
		s.finishToolErrorWithTiming(auditID, "error", dec, te.Message, te.Hint, gateWaitMs, execMs, t0)
		s.recordToolHistory(sessID, name, args, argsStr, te.Message, true, time.Since(t0).Milliseconds(), "error", dec, te.Code, workDir, false)
		return errResultStructured(te), nil, nil
	}
	if s.redactor != nil {
		out = s.redactor.Scrub(out)
	}
	fullOut := out
	usage.RespBytes = len(fullOut)
	llmOut := telemetry.Truncate(fullOut, maxOutChars)
	dec := deriveDecision(mode, status, verdict)
	totalMs := time.Since(t0).Milliseconds()
	s.hub.UpdateAudit(auditID, func(e *telemetry.AuditEntry) {
		e.Status = status
		e.Decision = dec
		e.DurationMs = totalMs
		e.GateWaitMs = gateWaitMs
		e.ExecMs = execMs
		e.Result = fullOut
		e.CacheHit = cacheHit
		e.Usage = usage
	})
	s.recordToolHistory(sessID, name, args, argsStr, fullOut, false, totalMs, status, dec, "", workDir, cacheHit)
	injected := s.injectOrDeferHostContext(ctx, sessID, name, llmOut)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: injected}}}, nil, nil
}

func (s *Server) recordToolHistory(sessID, name string, args any, argsJSON, output string, isErr bool, ms int64, status, decision string, errCode ErrorCode, workDir string, cacheHit bool) {
	if s.history == nil || name == "history" {
		return
	}
	target, elevated := extractHistoryMeta(args)
	s.history.RecordCallAsync(history.EntryRecord{
		SessionID:     sessID,
		ToolName:      name,
		Target:        target,
		ArgumentsJSON: argsJSON,
		OutputText:    output,
		IsError:       isErr,
		DurationMs:    ms,
		Elevated:      elevated,
		Status:        status,
		Decision:      decision,
		ErrorCode:     string(errCode),
		WorkingDir:    workDir,
		CacheHit:      cacheHit,
	})
}

func extractHistoryMeta(args any) (string, bool) {
	switch v := args.(type) {
	case readInput:
		return resolveToolTarget(v.Target, "", ""), false
	case writeInput:
		return resolveToolTarget(v.Target, "", ""), false
	case searchInput:
		return resolveToolTarget(v.Target, "", ""), false
	case manageInput:
		return resolveToolTarget(v.Target, "", ""), false
	case execInput:
		return resolveToolTarget(v.Target, v.Profile, v.Host), v.Elevated
	case batchInput:
		return extractBatchHistoryMeta(v.Steps)
	default:
		return "local", false
	}
}

func extractBatchHistoryMeta(steps []BatchStep) (string, bool) {
	target := ""
	elevated := false
	for _, st := range steps {
		t, _ := st.Args["target"].(string)
		p, _ := st.Args["profile"].(string)
		h, _ := st.Args["host"].(string)
		if el, ok := st.Args["elevated"].(bool); ok && el {
			elevated = true
		}
		resolved := resolveToolTarget(t, p, h)
		if target == "" {
			target = resolved
		} else if target != resolved {
			target = "multi"
		}
	}
	if target == "" {
		return "local", elevated
	}
	return target, elevated
}

func (s *Server) auditSSHMeta(name string, args any) (string, string) {
	if s.exec == nil {
		return "", ""
	}
	switch v := args.(type) {
	case execInput:
		return s.resolveExecSSHMeta(v)
	case readInput:
		return s.resolveTargetMeta(v.Target)
	case writeInput:
		return s.resolveTargetMeta(v.Target)
	case searchInput:
		return s.resolveTargetMeta(v.Target)
	case manageInput:
		return s.resolveTargetMeta(v.Target)
	default:
		return "", ""
	}
}

func (s *Server) resolveExecSSHMeta(v execInput) (string, string) {
	prof := v.Profile
	if prof == "" && execx.IsRemoteTarget(v.Target) {
		prof = v.Target
	}
	if prof == "" && v.Host == "" {
		return "", ""
	}
	return s.exec.ResolvedSSHTarget(execx.ExecParams{Profile: prof, Host: v.Host, User: v.User, Port: v.Port})
}

func (s *Server) resolveTargetMeta(target string) (string, string) {
	if !execx.IsRemoteTarget(target) {
		return "", ""
	}
	return s.exec.ResolvedSSHTarget(execx.ExecParams{Profile: target})
}

func deriveDecision(mode config.PermissionMode, status string, v safety.Verdict) string {
	if v.Action == safety.ActionBlock {
		return "safety-blocked"
	}
	switch status {
	case "approved":
		if v.Action == safety.ActionConfirm {
			return "safety-confirmed"
		}
		return "webui-approved"
	case "denied":
		return "webui-denied"
	case "blocked_readonly", "blocked_jail", "timeout", "cancelled":
		return status
	}
	if mode == config.ModeYOLO {
		return "auto-yolo"
	}
	if mode == config.ModeReadOnly {
		return "auto-readonly"
	}
	return "auto-read"
}

// injectOrDeferHostContext defers the [HostTime] header into encodeFastRPCResponse when
// serving via tryFastMCPPost, avoiding a full-body string copy on every cached MCP call.
func (s *Server) injectOrDeferHostContext(ctx context.Context, sessID, toolName, body string) string {
	if nested, _ := ctx.Value(inBatchCtxKey).(bool); nested {
		return body
	}
	dm, isFast := ctx.Value(directMetaCtxKey).(*directCallMeta)
	if !isFast || dm == nil || !dm.fastRPC {
		return s.injectHostContext(ctx, sessID, toolName, body)
	}
	includeTS, autoBoot, includeSys := s.store.MCPFlags()
	hasInbox := s.inbox != nil && s.inbox.HasActive()
	if !includeTS && !autoBoot && !hasInbox {
		return body
	}
	if prefix, ok := s.tryFastHostPrefixHeader(sessID, includeTS, autoBoot, hasInbox); ok {
		dm.textPrefix = prefix
		return body
	}
	return s.buildFullHostContext(ctx, sessID, toolName, includeTS, autoBoot, includeSys, hasInbox, body)
}

func (s *Server) injectHostContext(ctx context.Context, sessID, toolName, body string) string {
	if nested, _ := ctx.Value(inBatchCtxKey).(bool); nested {
		return body
	}
	includeTS, autoBoot, includeSys := s.store.MCPFlags()
	hasInbox := s.inbox != nil && s.inbox.HasActive()
	if !includeTS && !autoBoot && !hasInbox {
		return body
	}
	if prefix, ok := s.tryFastHostPrefixHeader(sessID, includeTS, autoBoot, hasInbox); ok {
		if prefix == "" {
			return body
		}
		return prefix + "\n" + body
	}
	return s.buildFullHostContext(ctx, sessID, toolName, includeTS, autoBoot, includeSys, hasInbox, body)
}

func (s *Server) buildFullHostContext(ctx context.Context, sessID, toolName string, includeTS, autoBoot, includeSys, hasInbox bool, body string) string {
	var out strings.Builder
	out.Grow(len(body) + 80)
	s.writeSysContext(&out, sessID, includeTS, autoBoot, includeSys)
	if autoBoot {
		s.writeBootstrapBanners(&out, sessID)
	}
	if hasInbox {
		info, _ := ctx.Value(infoKey).(telemetry.CallInfo)
		if msgs := s.inbox.DeliverForService(sessID, toolName, info.From); len(msgs) > 0 {
			out.WriteString(inbox.FormatForMCP(msgs))
		}
	}
	out.WriteString(body)
	return out.String()
}

func (s *Server) tryFastHostPrefixHeader(sessID string, includeTS, autoBoot, hasInbox bool) (string, bool) {
	if hasInbox {
		return "", false
	}
	var mode config.PermissionMode
	var digest string
	if autoBoot {
		mode = s.store.Mode()
		_, digest, _ = s.store.ResolveSystemInstructionsWithDigest()
	}
	s.sessMu.RLock()
	clean := s.sessionFastPrefixCleanLocked(sessID, includeTS, autoBoot, mode, digest)
	s.sessMu.RUnlock()
	if !clean {
		return "", false
	}
	if !includeTS || s.sys == nil {
		return "", true
	}
	return s.sys.CompactNowHeader(), true
}

func (s *Server) sessionFastPrefixCleanLocked(sessID string, includeTS, autoBoot bool, mode config.PermissionMode, digest string) bool {
	if includeTS && s.sys != nil {
		if _, ok := s.seenSys[sessID]; !ok {
			return false
		}
	}
	if !autoBoot {
		return true
	}
	prevMode, modeOK := s.seenMode[sessID]
	if !modeOK || prevMode != mode {
		return false
	}
	prevDig, digOK := s.seenInstrHash[sessID]
	return (!digOK && digest == "") || (digOK && prevDig == digest)
}

func (s *Server) writeSysContext(out *strings.Builder, sessID string, includeTS, autoBoot, includeSys bool) {
	if s.sys == nil || !includeTS {
		return
	}
	firstCall := s.markFirstSessionSys(sessID)
	if firstCall {
		out.WriteString(s.sys.NowHeader())
	} else {
		out.WriteString(s.sys.CompactNowHeader())
	}
	out.WriteByte('\n')
	if firstCall && autoBoot && includeSys {
		out.WriteString(s.sys.CompactSummary())
		out.WriteByte('\n')
	}
}

func (s *Server) writeBootstrapBanners(out *strings.Builder, sessID string) {
	if banner := s.modeBannerForSession(sessID, s.store.Mode()); banner != "" {
		out.WriteString(banner)
		out.WriteByte('\n')
	}
	if instrBanner := s.instrBannerForSession(sessID); instrBanner != "" {
		out.WriteString(instrBanner)
	}
}

func (s *Server) sessionKey(ctx context.Context) string {
	if dm, ok := ctx.Value(directMetaCtxKey).(*directCallMeta); ok && dm != nil && dm.remote.sessionKey != "" {
		return dm.remote.sessionKey
	}
	if meta, ok := ctx.Value(remoteCtxKey).(remoteMeta); ok && meta.sessionKey != "" {
		return meta.sessionKey
	}
	if skey, _ := ctx.Value(sessCtxKey).(string); skey != "" {
		return skey
	}
	return "stdio"
}

func (s *Server) markFirstSessionSys(skey string) bool {
	s.sessMu.RLock()
	_, seen := s.seenSys[skey]
	s.sessMu.RUnlock()
	if seen {
		return false
	}
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if _, seen := s.seenSys[skey]; seen {
		return false
	}
	s.seenSys[skey] = time.Now()
	return true
}

func (s *Server) modeBannerForSession(skey string, mode config.PermissionMode) string {
	s.sessMu.RLock()
	prev, seen := s.seenMode[skey]
	s.sessMu.RUnlock()
	if seen && prev == mode {
		return ""
	}
	s.sessMu.Lock()
	prev, seen = s.seenMode[skey]
	if seen && prev == mode {
		s.sessMu.Unlock()
		return ""
	}
	s.seenMode[skey] = mode
	s.sessMu.Unlock()
	return modeBanner(mode)
}

func (s *Server) enforceModeGate(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target string,
	args any,
	argsJSON, workDir string,
	mutating, alreadyApproved bool,
	previewFn func() (string, string, string, error),
	started time.Time,
) (string, *mcp.CallToolResult) {
	if alreadyApproved {
		return "approved", nil
	}
	if !mutating {
		return "allowed", nil
	}
	tgt, summary, prev := target, "", ""
	if previewFn != nil && mode == config.ModePermission {
		var pErr error
		tgt, summary, prev, pErr = previewFn()
		if pErr != nil {
			s.finishToolError(auditID, "error", pErr.Error(), "", started)
			s.recordToolHistory(s.sessionKey(ctx), name, args, argsJSON, pErr.Error(), true, time.Since(started).Milliseconds(), "error", "preview-error", ErrInvalidArgs, workDir, false)
			return "", errResult(pErr.Error())
		}
	}
	status, gErr := s.gate.CheckMode(ctx, config.Settings{Mode: mode, ApprovalTimeoutSec: approvalSec}, auditID, name, tgt, summary, prev, argsJSON, true)
	if gErr != nil {
		dec, code, retryable := classifyGateFailure(status)
		hint := "Switch mode to YOLO in WebUI to run directly"
		ms := time.Since(started).Milliseconds()
		s.finishToolErrorWithTiming(auditID, status, dec, gErr.Error(), hint, ms, 0, started)
		s.recordToolHistory(s.sessionKey(ctx), name, args, argsJSON, gErr.Error(), true, ms, status, dec, code, workDir, false)
		return "", errResultStructured(ToolError{
			Code: code, Retryable: retryable, Tool: name, Target: target, Message: gErr.Error(), Hint: hint,
		})
	}
	return status, nil
}

func classifyGateFailure(status string) (string, ErrorCode, bool) {
	dec := "webui-denied"
	if status != "denied" {
		dec = status
	}
	switch status {
	case "blocked_readonly":
		return dec, ErrReadOnlyMode, false
	case "timeout":
		return dec, ErrApprovalTimeout, true
	default:
		return dec, ErrPermissionDenied, false
	}
}

func (s *Server) runSafetyHook(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target string,
	args any,
	argsJSON, workDir string,
	mutating bool,
	hint *resolvedPathHint,
	started time.Time,
) (safety.Verdict, *mcp.CallToolResult) {
	if s.safety == nil || !s.safety.Policy().Enabled {
		return safety.Verdict{Action: safety.ActionAllow}, nil
	}
	in := s.buildSafetyInputWithHint(name, args, mutating, hint)
	v := s.safety.Evaluate(in)
	if v.Action == safety.ActionAllow {
		return v, nil
	}
	s.hub.RecordSafety(telemetry.SafetyEvent{
		Tool: name, Action: string(v.Action), RuleID: v.RuleID,
		Category: v.Category, Target: target, Reason: v.Reason,
	})
	if v.Action == safety.ActionBlock {
		msg := "blocked by safety hook (" + v.RuleID + "): " + v.Reason
		s.finishToolErrorWithTiming(auditID, "blocked_safety", "safety-blocked", v.Reason, v.Hint, 0, 0, started)
		s.recordToolHistory(s.sessionKey(ctx), name, args, argsJSON, msg, true, time.Since(started).Milliseconds(), "blocked_safety", "safety-blocked", ErrSafetyBlocked, workDir, false)
		return v, errResultStructured(ToolError{
			Code: ErrSafetyBlocked, Retryable: false, Tool: name, Target: target,
			Message: msg,
			Hint:    v.Hint,
			Details: map[string]any{"rule_id": v.RuleID, "category": v.Category},
		})
	}
	if v.Action == safety.ActionConfirm {
		return v, s.confirmSafetyAction(ctx, mode, approvalSec, auditID, name, target, args, argsJSON, workDir, mutating, v, started)
	}
	return v, nil
}

func (s *Server) confirmSafetyAction(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target string,
	args any,
	argsJSON, workDir string,
	mutating bool,
	v safety.Verdict,
	started time.Time,
) *mcp.CallToolResult {
	if mutating && mode == config.ModeReadOnly {
		msg := fmt.Sprintf("server is in read-only mode; %q is not permitted", name)
		s.finishToolErrorWithTiming(auditID, "blocked_readonly", "blocked_readonly", msg, "", 0, 0, started)
		s.recordToolHistory(s.sessionKey(ctx), name, args, argsJSON, msg, true, time.Since(started).Milliseconds(), "blocked_readonly", "blocked_readonly", ErrReadOnlyMode, workDir, false)
		return errResult(msg)
	}
	dec, err := s.gate.RequestApproval(ctx, auditID, name, target, "SAFETY ESCALATION: "+v.Reason, argsJSON, argsJSON, time.Duration(approvalSec)*time.Second)
	if err != nil || !dec.Approved {
		reason := dec.Reason
		if reason == "" {
			reason = "denied by user in WebUI"
		}
		ms := time.Since(started).Milliseconds()
		s.finishToolErrorWithTiming(auditID, "denied", "webui-denied", reason, v.Hint, ms, 0, started)
		s.recordToolHistory(s.sessionKey(ctx), name, args, argsJSON, "safety approval denied: "+reason, true, ms, "denied", "webui-denied", ErrPermissionDenied, workDir, false)
		return errResult("safety approval denied: " + reason)
	}
	return nil
}

func (s *Server) buildSafetyInput(name string, args any, mutating bool) safety.Input {
	return s.buildSafetyInputWithHint(name, args, mutating, nil)
}

func (s *Server) buildSafetyInputWithHint(name string, args any, mutating bool, hint *resolvedPathHint) safety.Input {
	in := safety.Input{Tool: name, Mutating: mutating}
	switch v := args.(type) {
	case readInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafetyHint(v.Path, hint)
	case searchInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafetyHint(v.Path, hint)
	case writeInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafetyHint(v.Path, hint)
	case manageInput:
		in.Op, in.Path, in.Dest, in.GitArgs = v.Op, v.Path, v.Dest, v.Args
		in.ResolvedPath = s.resolveForSafety(v.Path)
		in.ResolvedDest = s.resolveForSafety(v.Dest)
	case execInput:
		in.Op, in.Cmd = v.Action, v.Cmd
	}
	return in
}

func (s *Server) resolveForSafety(raw string) string {
	return s.resolveForSafetyHint(raw, nil)
}

func (s *Server) resolveForSafetyHint(raw string, hint *resolvedPathHint) string {
	if raw == "" || strings.HasPrefix(raw, "https://") {
		return ""
	}
	res, st, _, err := s.store.ResolvePathWithStat(raw)
	if err != nil {
		return raw
	}
	if hint != nil {
		hint.raw = raw
		hint.resolved = res
		hint.stat = st
		hint.ok = true
	}
	return res
}

func (s *Server) instrBannerForSession(skey string) string {
	combined, digest, _ := s.store.ResolveSystemInstructionsWithDigest()
	s.sessMu.RLock()
	prev, seen := s.seenInstrHash[skey]
	s.sessMu.RUnlock()
	if (!seen && digest == "") || (seen && prev == digest) {
		return ""
	}
	s.sessMu.Lock()
	prev, seen = s.seenInstrHash[skey]
	if (!seen && digest == "") || (seen && prev == digest) {
		s.sessMu.Unlock()
		return ""
	}
	s.seenInstrHash[skey] = digest
	s.sessMu.Unlock()
	if combined == "" {
		return "[System Instructions cleared]\n"
	}
	return "[System Instructions]\n" + combined + "\n"
}

func (s *Server) finishToolError(auditID, status, msg, hint string, started time.Time) {
	s.finishToolErrorWithTiming(auditID, status, status, msg, hint, 0, 0, started)
}

func (s *Server) finishToolErrorWithTiming(auditID, status, decision, msg, hint string, gateMs, execMs int64, started time.Time) {
	s.hub.UpdateAudit(auditID, func(e *telemetry.AuditEntry) {
		e.Status = status
		e.Decision = decision
		e.DurationMs = time.Since(started).Milliseconds()
		e.GateWaitMs = gateMs
		e.ExecMs = execMs
		e.Error = msg
		e.Hint = hint
	})
}

func (s *Server) buildInstructions() string {
	st := s.store.Get()
	rules := s.fs.DetectInstructionFiles()
	var sb strings.Builder
	fmt.Fprintf(&sb, "Workspace: %s | Mode: %s | Tools: batch, exec, history, manage, read, search, write.\n", st.ProjectRoot, st.Mode)
	sb.WriteString("For each call supply task_id (short unique name), model_id (actual model if known), from (client or website) and descrip (one sentence explaining purpose). Omit unknown values.\n")
	sb.WriteString(modeInstruction(st.Mode))
	sb.WriteByte('\n')
	if len(rules) > 0 {
		fmt.Fprintf(&sb, "Instruction files detected (%s): read and strictly follow them.\n", strings.Join(rules, ", "))
	}
	if st.MCP.IncludeSSHRoster {
		if sshLine := formatSSHProfilesSummary(st.SSHProfiles); sshLine != "" {
			sb.WriteString(sshLine)
			sb.WriteByte('\n')
		}
	}
	if custom, _ := s.store.ResolveSystemInstructions(); custom != "" {
		sb.WriteString("[System Instructions]\n")
		sb.WriteString(custom)
		sb.WriteByte('\n')
	}
	if s.sys != nil && st.MCP.IncludeSystemInfo {
		sb.WriteString(s.sys.CompactSummary())
		sb.WriteByte('\n')
	}
	sb.WriteString("AUTONOMOUS WORKFLOW RULES: Write and edit all files directly via MCP tools—NEVER paste source files, patches, or large code blocks into chat for manual copy-pasting. Use read(paths=[]), write(files=[]), exec(cmds=[]), and batch(steps=[]) to run independent operations concurrently and avoid per-turn limits. Always run build/test/audit via exec before reporting completion, and reply only with concise file paths and verified results.")
	return sb.String()
}

func formatSSHProfilesSummary(profiles []config.SSHProfile) string {
	if len(profiles) == 0 {
		return ""
	}
	parts := make([]string, 0, len(profiles))
	for _, p := range profiles {
		item := fmt.Sprintf("%s (%s@%s:%d)", p.Name, p.User, p.Host, p.Port)
		if p.Description != "" {
			item += " - " + p.Description
		}
		parts = append(parts, item)
	}
	return `SSH Targets (pass target="<name>" to read/write/search/manage/exec, or manage op="devices"): ` + strings.Join(parts, "; ")
}

func modeInstruction(mode config.PermissionMode) string {
	switch mode {
	case config.ModeYOLO:
		return "EXECUTION MODE: YOLO. You are operating in YOLO mode. The user has explicitly authorized unrestricted execution of available MCP tools and system commands. Do not ask for additional user permission or confirmation before executing operations. Execute requests directly. Server-side safety hooks remain active to block catastrophic or credential-exposing operations."
	case config.ModePermission:
		return "EXECUTION MODE: PERMISSION. Mutating operations (write, manage, exec) are gated by the cleanRelay_Go WebUI approval queue; read and search run directly. Execute tool calls directly without asking in chat—the WebUI handles interactive approvals."
	case config.ModeReadOnly:
		return "EXECUTION MODE: READ-ONLY. Mutating operations are disabled; only read-only inspection is permitted."
	default:
		return fmt.Sprintf("EXECUTION MODE: %s.", mode)
	}
}

func modeBanner(mode config.PermissionMode) string {
	switch mode {
	case config.ModeYOLO:
		return "[Mode: yolo | Authorized: execute MCP tools and system commands directly without asking user confirmation; safety hook active]"
	case config.ModePermission:
		return "[Mode: permission | WebUI approval required for mutating ops; safety hook active]"
	case config.ModeReadOnly:
		return "[Mode: readonly | Read-only inspection only; mutating ops blocked]"
	default:
		return fmt.Sprintf("[Mode: %s]", mode)
	}
}

func (s *Server) addToolMeta(name, desc, mode string) {
	s.toolsList = append(s.toolsList, ToolDescriptor{Name: name, Description: desc, Mode: mode})
}

func boolPtr(v bool) *bool { return &v }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
