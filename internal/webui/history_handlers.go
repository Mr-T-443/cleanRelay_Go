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

func (s *Server) handleHistorySearch(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []history.EntrySummary{}})
		return
	}
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("q"))
	errOnly := strings.EqualFold(q.Get("errors_only"), "true") || q.Get("errors_only") == "1"
	list, err := s.history.SearchFiltered(raw, q.Get("session_id"), q.Get("tool"), q.Get("target"), errOnly, parseQueryIntFromValues(q, "limit", 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": list, "query": raw})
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

func (s *Server) handleLockSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Locked bool   `json:"locked"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	snap, err := s.exec.SetHumanLock(body.ID, body.Locked)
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

func (s *Server) handleSessionsHistory(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"sessions": []history.TerminalSessionRecord{},
			"hits":     []history.TerminalChunkHit{},
		})
		return
	}
	qv := r.URL.Query()
	limit := parseQueryIntFromValues(qv, "limit", 50)
	q := strings.TrimSpace(qv.Get("q"))
	sessions, err := s.history.ListTerminalSessions(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	hits := []history.TerminalChunkHit{}
	if q != "" {
		if found, sErr := s.history.SearchTerminalHistory(q, limit); sErr == nil {
			hits = found
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
		"hits":     hits,
	})
}

func (s *Server) handleSessionTranscript(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "history disabled"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing session id"})
		return
	}
	sess, chunks, err := s.history.ReadTerminalTranscript(id, parseQueryInt(r, "limit", 200))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "chunks": chunks})
}

func (s *Server) handleKillElevated(w http.ResponseWriter, _ *http.Request) {
	n := s.exec.KillElevated()
	s.hub.Log(telemetry.LevelWarn, "SEC", "Kill-elevated stopped %d session(s)", n)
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
