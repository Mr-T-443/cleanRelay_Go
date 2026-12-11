package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/execx"
	"cleanrelay/internal/fsops"
	"cleanrelay/internal/history"
	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type historyInput struct {
	Op         string `json:"op" jsonschema:"sessions | recent | search | read | terminals | terminal_read | inbox | stats"`
	SessionID  string `json:"session_id,omitempty" jsonschema:"Filter by MCP session_id"`
	Tool       string `json:"tool,omitempty" jsonschema:"Filter by tool name"`
	Target     string `json:"target,omitempty" jsonschema:"Filter by target (local or SSH profile)"`
	ErrorsOnly bool   `json:"errors_only,omitempty" jsonschema:"Return only failed/blocked/denied entries"`
	Status     string `json:"status,omitempty" jsonschema:"Optional inbox status filter (pending|delivered|acknowledged)"`
	Query      string `json:"query,omitempty" jsonschema:"Full-text search query for search, terminals, or inbox"`
	ID         int64  `json:"id,omitempty" jsonschema:"Entry ID for op=read"`
	TerminalID string `json:"terminal_id,omitempty" jsonschema:"Terminal session ID for op=terminal_read"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Max entries to return (default 25, max 200)"`
}

func (s *Server) handleHistory(ctx context.Context, in historyInput) (*mcp.CallToolResult, any, error) {
	op := strings.ToLower(strings.TrimSpace(in.Op))
	if op == "" {
		op = "recent"
	}
	return s.runTool(ctx, "history", op, in, false, nil, func() (string, bool, error) {
		out, err := s.execHistoryOp(op, in)
		return out, false, err
	})
}

func (s *Server) execHistoryOp(op string, in historyInput) (string, error) {
	if s.history == nil {
		return "", errors.New("history database is disabled")
	}
	payload, err := s.queryHistoryOp(op, in)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(payload)
	return string(b), err
}

func (s *Server) queryHistoryOp(op string, in historyInput) (any, error) {
	switch op {
	case "sessions":
		return s.history.Sessions(in.Limit)
	case "recent":
		return s.history.RecentFiltered(in.SessionID, in.Tool, in.Target, in.ErrorsOnly, in.Limit)
	case "search":
		return s.history.SearchFiltered(in.Query, in.SessionID, in.Tool, in.Target, in.ErrorsOnly, in.Limit)
	case "read":
		if in.ID <= 0 {
			return nil, errors.New("id > 0 is required for history op=read")
		}
		return s.history.ReadEntry(in.ID)
	case "terminals":
		return s.queryTerminalHistory(in.Query, in.Limit)
	case "terminal_read":
		return s.queryTerminalTranscript(in.TerminalID, in.Limit)
	case "inbox":
		return s.history.ListInboxHistory(in.Status, in.SessionID, in.Query, in.Limit)
	case "stats":
		return s.history.Stats(), nil
	default:
		return nil, fmt.Errorf("unknown history op %q (use sessions, recent, search, read, terminals, terminal_read, inbox, stats)", op)
	}
}

func (s *Server) queryTerminalHistory(query string, limit int) (any, error) {
	if strings.TrimSpace(query) != "" {
		return s.history.SearchTerminalHistory(query, limit)
	}
	return s.history.ListTerminalSessions(limit)
}

func (s *Server) queryTerminalTranscript(termID string, limit int) (any, error) {
	id := strings.TrimSpace(termID)
	if id == "" {
		return nil, errors.New("terminal_id is required for history op=terminal_read")
	}
	sess, chunks, err := s.history.ReadTerminalTranscript(id, limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session": sess, "chunks": chunks}, nil
}

func (s *Server) handleManageDevices() (string, error) {
	st := s.store.Redacted()
	type deviceEntry struct {
		Target      string `json:"target"`
		Kind        string `json:"kind"`
		Address     string `json:"address,omitempty"`
		DefaultCWD  string `json:"default_cwd,omitempty"`
		AllowSudo   bool   `json:"allow_sudo"`
		Tags        string `json:"tags,omitempty"`
		Description string `json:"description,omitempty"`
	}
	out := make([]deviceEntry, 0, 1+len(st.SSHProfiles))
	out = append(out, deviceEntry{
		Target:      "local",
		Kind:        "local",
		DefaultCWD:  st.ProjectRoot,
		AllowSudo:   st.AllowSudo,
		Description: "Host machine running cleanRelay_Go",
	})
	for _, p := range st.SSHProfiles {
		out = append(out, deviceEntry{
			Target:      p.Name,
			Kind:        "ssh",
			Address:     fmt.Sprintf("%s@%s:%d", p.User, p.Host, p.Port),
			DefaultCWD:  p.DefaultCWD,
			AllowSudo:   p.AllowSudo || st.AllowSudo,
			Tags:        p.Tags,
			Description: p.Description,
		})
	}
	b, err := json.Marshal(out)
	return string(b), err
}

type manageStatusResponse struct {
	Service        string                  `json:"service"`
	Version        string                  `json:"version"`
	Mode           config.PermissionMode   `json:"mode"`
	ProjectRoot    string                  `json:"project_root"`
	FolderJail     bool                    `json:"folder_jail"`
	AllowSudo      bool                    `json:"allow_sudo"`
	ActiveSessions int                     `json:"active_sessions"`
	Terminals      int                     `json:"terminals"`
	SSHProfiles    int                     `json:"ssh_profiles"`
	Cache          cache.Metrics           `json:"cache"`
	Stats          telemetry.StatsSnapshot `json:"stats"`
	History        *history.Stats          `json:"history,omitempty"`
}

func (s *Server) handleManageStatus() (string, error) {
	mode, root, jail, allowSudo, sshCount := s.store.StatusSummary()
	payload := manageStatusResponse{
		Service:        ServerName,
		Version:        ServerVersion,
		Mode:           mode,
		ProjectRoot:    root,
		FolderJail:     jail,
		AllowSudo:      allowSudo,
		ActiveSessions: s.ActiveSessions(),
		Terminals:      s.exec.Count(),
		SSHProfiles:    sshCount,
		Cache:          s.cache.Stats(),
		Stats:          s.hub.Stats(),
	}
	if s.history != nil {
		hs := s.history.Stats()
		payload.History = &hs
	}
	b, err := json.Marshal(payload)
	return string(b), err
}

func (s *Server) handleManageAck(idOrAll, note string) string {
	type ackResp struct {
		OK           bool   `json:"ok"`
		Acknowledged int    `json:"acknowledged"`
		Message      string `json:"message"`
	}
	if s.inbox == nil {
		b, _ := json.Marshal(ackResp{OK: false, Message: "Live guidance inbox is not configured."})
		return string(b)
	}
	n := s.inbox.Acknowledge(idOrAll, note)
	b, _ := json.Marshal(ackResp{
		OK:           true,
		Acknowledged: n,
		Message:      fmt.Sprintf("Acknowledged %d live guidance message(s).", n),
	})
	return string(b)
}

func (s *Server) handleManageTransfer(ctx context.Context, op string, in manageInput) (*mcp.CallToolResult, any, error) {
	if !execx.IsRemoteTarget(in.Target) {
		return errResult(fmt.Sprintf("manage op=%s requires a non-local SSH target profile", op)), nil, nil
	}
	if strings.TrimSpace(in.Path) == "" || strings.TrimSpace(in.Dest) == "" {
		return errResult(fmt.Sprintf("manage op=%s requires both path and dest", op)), nil, nil
	}
	label := fmt.Sprintf("%s %s -> [%s] %s", op, in.Path, in.Target, in.Dest)
	return s.runTool(ctx, "manage", label, in, true,
		func() (string, string, string, error) {
			return label, strings.ToUpper(op) + " transfer", label, nil
		},
		func() (string, bool, error) {
			out, err := s.execManageTransfer(ctx, op, in)
			return out, false, err
		})
}

func (s *Server) execManageTransfer(ctx context.Context, op string, in manageInput) (string, error) {
	if op == "push" {
		localPath, _, err := s.store.ResolvePath(in.Path)
		if err != nil {
			return "", err
		}
		out, err := s.exec.TransferToRemote(ctx, in.Target, localPath, in.Dest)
		if err == nil {
			s.cache.InvalidateTarget(in.Target)
		}
		return out, err
	}
	localDest, _, err := s.store.ResolvePath(in.Dest)
	if err != nil {
		return "", err
	}
	if err := s.store.AssertWritable(localDest); err != nil {
		return "", err
	}
	unlock := s.pathLock.Lock(localDest)
	defer unlock()
	out, err := s.exec.TransferFromRemote(ctx, in.Target, in.Path, localDest)
	if err == nil {
		s.cache.InvalidatePath(localDest)
	}
	return out, err
}

func (s *Server) writeRemoteFile(ctx context.Context, target string, p fsops.WriteParams) (string, error) {
	rp, oldText, err := s.exec.RemoteReadText(ctx, target, p.Path)
	if err != nil {
		return "", err
	}
	newText, _, err := fsops.ComputeNewText(rp, oldText, p)
	if err != nil {
		return "", err
	}
	diff := fsops.UnifiedDiff("a/"+rp, "b/"+rp, oldText, newText)
	if p.DryRun {
		return fsops.FormatWriteAck(target, rp, newText, diff, true, true), nil
	}
	written, err := s.exec.RemoteWriteAtomic(ctx, target, rp, []byte(newText))
	if err != nil {
		return "", err
	}
	s.cache.InvalidateTarget(target)
	return fsops.FormatWriteAck(target, written, newText, diff, false, p.Diff), nil
}

func (s *Server) remoteCacheTTL(target string) (time.Duration, bool) {
	prof, ok := s.store.LookupSSHProfile(target)
	if !ok || !prof.CacheEnabled {
		return 0, false
	}
	ttl := prof.CacheTTLSec
	if ttl <= 0 {
		ttl = 60
	}
	return time.Duration(ttl) * time.Second, true
}

func (s *Server) remoteReadCached(ctx context.Context, target, path string, start, end int, num, tree bool, depth int, info, refresh bool) (string, bool, error) {
	ttl, enabled := s.remoteCacheTTL(target)
	key := fmt.Sprintf("read:%s:%d:%d:%v:%v:%d:%v", path, start, end, num, tree, depth, info)
	if enabled {
		if val, hit := s.cache.GetRemote(target, key, refresh); hit {
			return val, true, nil
		}
	}
	out, err := s.exec.RemoteRead(ctx, target, path, start, end, num, tree, depth, info)
	if err == nil && enabled {
		s.cache.PutRemote(target, key, out, ttl)
	}
	return out, false, err
}

func (s *Server) remoteSearchCached(ctx context.Context, in searchInput) (string, bool, error) {
	ttl, enabled := s.remoteCacheTTL(in.Target)
	key := fmt.Sprintf("search:%s:%s:%s:%v:%v:%v:%d:%d", in.Query, in.Path, in.Glob, in.Regex, in.CaseSensitive, in.NamesOnly, in.Context, in.MaxResults)
	if enabled {
		if val, hit := s.cache.GetRemote(in.Target, key, in.Refresh); hit {
			return val, true, nil
		}
	}
	out, err := s.exec.RemoteSearch(ctx, in.Target, in.Query, in.Path, in.Glob, in.Regex, in.CaseSensitive, in.NamesOnly, in.Context, in.MaxResults)
	if err == nil && enabled {
		s.cache.PutRemote(in.Target, key, out, ttl)
	}
	return out, false, err
}

func (s *Server) invalidateForTarget(target string) {
	if execx.IsRemoteTarget(target) {
		s.cache.InvalidateTarget(target)
		return
	}
	s.cache.InvalidateIndexes()
}

func resolveToolTarget(target, profile, host string) string {
	if execx.IsRemoteTarget(target) {
		return strings.TrimSpace(target)
	}
	if p := strings.TrimSpace(profile); p != "" {
		return p
	}
	if h := strings.TrimSpace(host); h != "" {
		return h
	}
	return "local"
}
