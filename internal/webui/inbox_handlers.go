package webui

import (
	"encoding/json"
	"net/http"

	"cleanrelay/internal/inbox"
	"cleanrelay/internal/telemetry"
)

func (s *Server) handleGetInbox(w http.ResponseWriter, _ *http.Request) {
	if s.inbox == nil {
		writeJSON(w, http.StatusOK, inbox.Snapshot{Messages: []inbox.Message{}})
		return
	}
	writeJSON(w, http.StatusOK, s.inbox.Snapshot())
}

func (s *Server) handleEnqueueInbox(w http.ResponseWriter, r *http.Request) {
	if s.inbox == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "live guidance inbox unavailable"})
		return
	}
	var body struct {
		Text          string `json:"text"`
		Category      string `json:"category"`
		Priority      string `json:"priority"`
		TargetSession string `json:"target_session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	msg, err := s.inbox.EnqueueForSession(body.Text, body.Category, body.Priority, body.TargetSession)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.hub.Log(telemetry.LevelInfo, "USER", "Queued live guidance %s [%s/%s]", msg.ID, msg.Category, msg.Priority)
	writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
}

func (s *Server) handleDeleteInbox(w http.ResponseWriter, r *http.Request) {
	if s.inbox == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id := r.PathValue("id")
	if !s.inbox.Delete(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "message not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "inbox": s.inbox.Snapshot()})
}

func (s *Server) handleClearInbox(w http.ResponseWriter, r *http.Request) {
	if s.inbox == nil {
		writeJSON(w, http.StatusOK, map[string]any{"removed": 0})
		return
	}
	var body struct {
		OnlyAcknowledged *bool `json:"only_acknowledged"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	onlyAck := true
	if body.OnlyAcknowledged != nil {
		onlyAck = *body.OnlyAcknowledged
	}
	removed := s.inbox.Clear(onlyAck)
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "inbox": s.inbox.Snapshot()})
}
