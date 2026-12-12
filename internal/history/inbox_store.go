package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	compactThreshold = 256
)

// InboxRecord mirrors a persisted live user guidance message in inbox.jsonl.
type InboxRecord struct {
	ID             string `json:"id"`
	Text           string `json:"text"`
	Category       string `json:"category"`
	Priority       string `json:"priority"`
	Status         string `json:"status"`
	TargetSession  string `json:"target_session,omitempty"`
	CreatedAt      string `json:"created_at"`
	DeliveredAt    string `json:"delivered_at,omitempty"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	DeliveredTool  string `json:"delivered_tool,omitempty"`
	AckNote        string `json:"ack_note,omitempty"`
}

type inboxOpLog struct {
	Op     string      `json:"op"` // upsert | delete | clear_ack | clear_all
	ID     string      `json:"id,omitempty"`
	Record InboxRecord `json:"record,omitempty"`
}

func (s *Store) sessionsPath() string {
	return filepath.Join(s.dir, "sessions.jsonl")
}

func (s *Store) inboxPath() string {
	return filepath.Join(s.dir, "inbox.jsonl")
}

func (s *Store) loadSessionsFile() error {
	path := s.sessionsPath()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	if _, err := recoverJSONLTail(path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 32*1024)
	for {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			s.applySessionLine(line)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

func (s *Store) applySessionLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var rec SessionRecord
	if err := json.Unmarshal(trimmed, &rec); err != nil || rec.SessionID == "" {
		return
	}
	s.mergeSessionLocked(rec)
}

func (s *Store) mergeSessionLocked(rec SessionRecord) SessionRecord {
	existing, ok := s.sessions[rec.SessionID]
	if !ok {
		cp := rec
		s.sessions[rec.SessionID] = &cp
		return cp
	}
	mergeSessionFields(existing, rec)
	return *existing
}

func mergeSessionFields(dst *SessionRecord, src SessionRecord) {
	if src.ClientName != "" {
		dst.ClientName = src.ClientName
	}
	if src.ClientVersion != "" {
		dst.ClientVersion = src.ClientVersion
	}
	if src.Hostname != "" {
		dst.Hostname = src.Hostname
	}
	if src.InitialCWD != "" {
		dst.InitialCWD = src.InitialCWD
	}
	if dst.CreatedAt == "" && src.CreatedAt != "" {
		dst.CreatedAt = src.CreatedAt
	}
	if src.LastSeenAt != "" && src.LastSeenAt >= dst.LastSeenAt {
		dst.LastSeenAt = src.LastSeenAt
	}
	if src.CallCount > dst.CallCount {
		dst.CallCount = src.CallCount
	}
}

// UpsertSession inserts or updates AI client session metadata in sessions.jsonl.
func (s *Store) UpsertSession(rec SessionRecord) error {
	if s == nil || strings.TrimSpace(rec.SessionID) == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if rec.CreatedAt == "" {
		rec.CreatedAt = now
	}
	if rec.LastSeenAt == "" {
		rec.LastSeenAt = now
	}

	s.idxMu.Lock()
	merged := s.mergeSessionLocked(rec)
	totalSess := int64(len(s.sessions))
	s.idxMu.Unlock()
	s.totalSessions.Store(totalSess)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.appendSessionLineLocked(merged)
}

func (s *Store) appendSessionLineLocked(rec SessionRecord) error {
	raw, err := marshalCompactJSONLine(rec)
	if err != nil {
		return err
	}
	if s.sessFile == nil {
		f, oErr := os.OpenFile(s.sessionsPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if oErr != nil {
			s.reportError("open_sessions", oErr)
			return oErr
		}
		_ = os.Chmod(s.sessionsPath(), 0o600)
		s.sessFile = f
	}
	if _, err := s.sessFile.Write(raw); err != nil {
		s.reportError("write_session", err)
		return err
	}
	s.totalBytes.Add(int64(len(raw)))
	s.sessWrites++
	if s.sessWrites >= compactThreshold {
		s.sessWrites = 0
		_ = s.compactSessionsLocked()
	}
	return nil
}

func (s *Store) compactSessionsLocked() error {
	s.idxMu.RLock()
	recs := make([]SessionRecord, 0, len(s.sessions))
	for _, sr := range s.sessions {
		recs = append(recs, *sr)
	}
	s.idxMu.RUnlock()
	slices.SortFunc(recs, func(a, b SessionRecord) int {
		return strings.Compare(a.CreatedAt, b.CreatedAt)
	})
	if s.sessFile != nil {
		_ = s.sessFile.Close()
		s.sessFile = nil
	}
	return writeCompactedJSONL(s.sessionsPath(), func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		for _, r := range recs {
			if err := enc.Encode(r); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) loadInboxFile() error {
	path := s.inboxPath()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	if _, err := recoverJSONLTail(path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 32*1024)
	for {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			s.applyInboxLine(line)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

func (s *Store) applyInboxLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	var op inboxOpLog
	if err := json.Unmarshal(trimmed, &op); err == nil && op.Op != "" {
		s.applyInboxOpLocked(op)
		return
	}
	// Fallback: accept raw InboxRecord JSONL lines directly
	var rec InboxRecord
	if err := json.Unmarshal(trimmed, &rec); err == nil && rec.ID != "" {
		s.upsertInboxMapLocked(rec)
	}
}

func (s *Store) applyInboxOpLocked(op inboxOpLog) {
	switch op.Op {
	case "upsert":
		if op.Record.ID != "" {
			s.upsertInboxMapLocked(op.Record)
		}
	case "delete":
		s.deleteInboxMapLocked(op.ID)
	case "clear_ack":
		s.clearInboxMapLocked(true)
	case "clear_all":
		s.clearInboxMapLocked(false)
	}
}

func (s *Store) upsertInboxMapLocked(r InboxRecord) {
	if _, exists := s.inbox[r.ID]; !exists {
		s.inboxOrder = append(s.inboxOrder, r.ID)
	}
	s.inbox[r.ID] = r
}

func (s *Store) deleteInboxMapLocked(id string) {
	if _, exists := s.inbox[id]; !exists {
		return
	}
	delete(s.inbox, id)
	s.inboxOrder = slices.DeleteFunc(s.inboxOrder, func(v string) bool { return v == id })
}

func (s *Store) clearInboxMapLocked(onlyAck bool) {
	if !onlyAck {
		clear(s.inbox)
		s.inboxOrder = s.inboxOrder[:0]
		return
	}
	s.inboxOrder = slices.DeleteFunc(s.inboxOrder, func(id string) bool {
		if r, ok := s.inbox[id]; ok && r.Status == "acknowledged" {
			delete(s.inbox, id)
			return true
		}
		return false
	})
}

// UpsertInboxMessage persists a live guidance message into inbox.jsonl.
func (s *Store) UpsertInboxMessage(r InboxRecord) error {
	if s == nil || strings.TrimSpace(r.ID) == "" {
		return nil
	}
	s.idxMu.Lock()
	s.upsertInboxMapLocked(r)
	n := int64(len(s.inbox))
	s.idxMu.Unlock()
	s.inboxMessages.Store(n)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.appendInboxOpLocked(inboxOpLog{Op: "upsert", Record: r})
}

// DeleteInboxMessage removes a persisted guidance message by ID.
func (s *Store) DeleteInboxMessage(id string) error {
	if s == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	s.idxMu.Lock()
	s.deleteInboxMapLocked(id)
	n := int64(len(s.inbox))
	s.idxMu.Unlock()
	s.inboxMessages.Store(n)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.appendInboxOpLocked(inboxOpLog{Op: "delete", ID: id})
}

// ClearInboxMessages deletes acknowledged (or all) persisted guidance messages.
func (s *Store) ClearInboxMessages(onlyAcknowledged bool) error {
	if s == nil {
		return nil
	}
	s.idxMu.Lock()
	s.clearInboxMapLocked(onlyAcknowledged)
	n := int64(len(s.inbox))
	s.idxMu.Unlock()
	s.inboxMessages.Store(n)

	op := "clear_all"
	if onlyAcknowledged {
		op = "clear_ack"
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.appendInboxOpLocked(inboxOpLog{Op: op})
}

func (s *Store) appendInboxOpLocked(op inboxOpLog) error {
	raw, err := marshalCompactJSONLine(op)
	if err != nil {
		return err
	}
	if s.inboxFile == nil {
		f, oErr := os.OpenFile(s.inboxPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if oErr != nil {
			s.reportError("open_inbox", oErr)
			return oErr
		}
		_ = os.Chmod(s.inboxPath(), 0o600)
		s.inboxFile = f
	}
	if _, err := s.inboxFile.Write(raw); err != nil {
		s.reportError("write_inbox", err)
		return err
	}
	s.totalBytes.Add(int64(len(raw)))
	s.inboxWrites++
	if s.inboxWrites >= compactThreshold {
		s.inboxWrites = 0
		_ = s.compactInboxLocked()
	}
	return nil
}

func (s *Store) compactInboxLocked() error {
	s.idxMu.RLock()
	recs := make([]InboxRecord, 0, len(s.inboxOrder))
	for _, id := range s.inboxOrder {
		if r, ok := s.inbox[id]; ok {
			recs = append(recs, r)
		}
	}
	s.idxMu.RUnlock()
	if s.inboxFile != nil {
		_ = s.inboxFile.Close()
		s.inboxFile = nil
	}
	return writeCompactedJSONL(s.inboxPath(), func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		for _, r := range recs {
			if err := enc.Encode(inboxOpLog{Op: "upsert", Record: r}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListInboxHistory returns persisted guidance messages newest-first with optional filters.
func (s *Store) ListInboxHistory(status, sessionID, query string, limit int) ([]InboxRecord, error) {
	if s == nil {
		return []InboxRecord{}, nil
	}
	limit = clampLimit(limit)
	st := strings.TrimSpace(status)
	sid := strings.TrimSpace(sessionID)
	qLow := strings.ToLower(strings.TrimSpace(query))

	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	out := make([]InboxRecord, 0, min(limit, len(s.inboxOrder)))
	for i := len(s.inboxOrder) - 1; i >= 0 && len(out) < limit; i-- {
		r, ok := s.inbox[s.inboxOrder[i]]
		if !ok || !inboxMatchesFilter(r, st, sid, qLow) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func inboxMatchesFilter(r InboxRecord, status, sessionID, qLow string) bool {
	if status != "" && r.Status != status {
		return false
	}
	if sessionID != "" && r.SessionID != sessionID && r.TargetSession != sessionID {
		return false
	}
	if qLow == "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Text), qLow) ||
		strings.Contains(strings.ToLower(r.AckNote), qLow) ||
		strings.Contains(strings.ToLower(r.Category), qLow) ||
		strings.Contains(strings.ToLower(r.DeliveredTool), qLow)
}

// LoadInboxMessages loads up to limit persisted guidance messages ordered oldest-first.
func (s *Store) LoadInboxMessages(limit int) ([]InboxRecord, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	s.idxMu.RLock()
	defer s.idxMu.RUnlock()
	out := make([]InboxRecord, 0, min(limit, len(s.inboxOrder)))
	for _, id := range s.inboxOrder {
		if r, ok := s.inbox[id]; ok {
			out = append(out, r)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func writeCompactedJSONL(target string, writeFn func(io.Writer) error) error {
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 32*1024)
	if err := writeFn(bw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, target)
}
