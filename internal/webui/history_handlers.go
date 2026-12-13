package webui

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"cleanrelay/internal/execx"
	"cleanrelay/internal/history"
	"cleanrelay/internal/telemetry"
)

func (s *Server) handleHistorySessions(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []history.SessionRecord{}})
		return
	}
	limit := parseQueryInt(r, "limit", 50)
	list, err := s.history.Sessions(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (s *Server) handleHistoryRecent(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []history.EntrySummary{}})
		return
	}
	q := r.URL.Query()
	errOnly := strings.EqualFold(q.Get("errors_only"), "true") || q.Get("errors_only") == "1"
	list, err := s.history.RecentFiltered(q.Get("session_id"), q.Get("tool"), q.Get("target"), errOnly, parseQueryIntFromValues(q, "limit", 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": list})
}

type historySearchResponse struct {
	Entries []history.EntrySummary `json:"entries"`
	Query   string                 `json:"query"`
}

type historyEntriesResponse struct {
	Entries []history.EntrySummary `json:"entries"`
}

func (s *Server) handleHistorySearch(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, historyEntriesResponse{Entries: []history.EntrySummary{}})
		return
	}
	opts := parseHistorySearchQuery(r.URL.RawQuery)
	list, err := s.history.SearchWithOptions(opts)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, historySearchResponse{Entries: list, Query: opts.Query})
}

func parseHistorySearchQuery(rawQuery string) history.SearchOptions {
	opts := history.SearchOptions{Limit: 50}
	rem := rawQuery
	for rem != "" {
		part, next, _ := strings.Cut(rem, "&")
		rem = next
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" {
			continue
		}
		applyHistorySearchParam(&opts, k, unescapeQueryFast(v))
	}
	return opts
}

func applyHistorySearchParam(opts *history.SearchOptions, key, val string) {
	switch key {
	case "q":
		opts.Query = strings.TrimSpace(val)
	case "session_id":
		opts.SessionID = val
	case "tool":
		opts.ToolName = val
	case "target":
		opts.Target = val
	case "errors_only":
		opts.ErrorsOnly = isQueryTrue(val)
	case "regex":
		opts.Regex = isQueryTrue(val)
	case "case_sensitive":
		opts.CaseSensitive = isQueryTrue(val)
	case "limit":
		opts.Limit = parsePositiveIntOr(val, opts.Limit)
	}
}

func parsePositiveIntOr(raw string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	return def
}

func unescapeQueryFast(s string) string {
	if strings.IndexByte(s, '%') < 0 && strings.IndexByte(s, '+') < 0 {
		return s
	}
	if dec, err := url.QueryUnescape(s); err == nil {
		return dec
	}
	return s
}

func isQueryTrue(v string) bool {
	s := strings.TrimSpace(v)
	return s == "1" || strings.EqualFold(s, "true")
}

func (s *Server) handleHistoryExport(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "history disabled"})
		return
	}
	q := r.URL.Query()
	errOnly := strings.EqualFold(q.Get("errors_only"), "true") || q.Get("errors_only") == "1"
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="cleanrelay-history.jsonl"`)
	_, _ = s.history.ExportJSONL(w, q.Get("session_id"), q.Get("tool"), q.Get("target"), errOnly, parseQueryIntFromValues(q, "limit", 1000))
}

func (s *Server) handleHistoryEntry(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "history disabled"})
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid history id"})
		return
	}
	rec, err := s.history.ReadEntry(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": rec})
}

func (s *Server) handleHistoryStats(w http.ResponseWriter, _ *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, history.Stats{Enabled: false})
		return
	}
	writeJSON(w, http.StatusOK, s.history.Stats())
}

func (s *Server) handleHistoryInbox(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, map[string]any{"messages": []history.InboxRecord{}})
		return
	}
	q := r.URL.Query()
	list, err := s.history.ListInboxHistory(q.Get("status"), q.Get("session_id"), q.Get("q"), parseQueryIntFromValues(q, "limit", 100))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": list})
}

func (s *Server) handleSignalSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Signal string `json:"signal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.exec.Signal(body.ID, body.Signal); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "signaled"})
}

func (s *Server) handleResizeSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.exec.Resize(body.ID, body.Cols, body.Rows); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resized"})
}

func (s *Server) handleRemoveSession(w http.ResponseWriter, r *http.Request) {
	var body struct{ ID string `json:"id"` }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.exec.RemoveSession(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) handleRenameSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	snap, err := s.exec.SetSessionName(body.ID, body.Name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": snap})
}

func (s *Server) handleRespawnSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	snap, err := s.exec.RespawnSession(r.Context(), body.ID, s.store.Get().ProjectRoot)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": snap})
}

func (s *Server) handleActiveExecs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"active": s.exec.ListActiveExecs()})
}

func (s *Server) handleCancelExec(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID           string `json:"id"`
		Target       string `json:"target"`
		ElevatedOnly bool   `json:"elevated_only"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if id := strings.TrimSpace(body.ID); id != "" {
		if err := s.exec.CancelExec(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "cancelled": 1, "ids": []string{id}})
		return
	}
	ids := s.exec.CancelExecs(execx.CancelFilter{
		Target:       strings.TrimSpace(body.Target),
		ElevatedOnly: body.ElevatedOnly,
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "cancelled": len(ids), "ids": ids})
}

func (s *Server) handleRefreshClientDNS(w http.ResponseWriter, _ *http.Request) {
	queued := s.hub.RefreshClientDNS()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "queued": queued, "clients": s.hub.ListClients()})
}

func (s *Server) handleKillElevated(w http.ResponseWriter, _ *http.Request) {
	n := s.exec.KillElevated()
	s.hub.Log(telemetry.LevelWarn, "SEC", "Kill-elevated stopped %d execution(s)", n)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "stopped": n})
}

func (s *Server) handleListSSHProfiles(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"profiles": s.store.Redacted().SSHProfiles})
}

func (s *Server) handleTestNamedSSHProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	res := s.exec.TestSSH(r.Context(), execx.ExecParams{Profile: name})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTrustNamedSSHProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	res, err := s.exec.TrustHostKey(r.Context(), execx.ExecParams{Profile: name})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func parseQueryInt(r *http.Request, key string, def int) int {
	if r.URL.RawQuery == "" {
		return def
	}
	return parseQueryIntFromValues(r.URL.Query(), key, def)
}

func parseQueryIntFromValues(q url.Values, key string, def int) int {
	raw := strings.TrimSpace(q.Get(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return def
	}
	return v
}
