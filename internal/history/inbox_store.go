package history

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// InboxRecord mirrors a persisted live user guidance message in SQLite.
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

func initInboxSchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS inbox_messages (
		id TEXT PRIMARY KEY,
		text TEXT NOT NULL,
		category TEXT NOT NULL DEFAULT 'instruction',
		priority TEXT NOT NULL DEFAULT 'normal',
		status TEXT NOT NULL DEFAULT 'pending',
		target_session TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		delivered_at TEXT NOT NULL DEFAULT '',
		acknowledged_at TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL DEFAULT '',
		delivered_tool TEXT NOT NULL DEFAULT '',
		ack_note TEXT NOT NULL DEFAULT ''
	);`)
	if err != nil {
		return fmt.Errorf("init inbox schema: %w", err)
	}
	return nil
}

// UpsertInboxMessage persists a live guidance message into history.db.
func (s *Store) UpsertInboxMessage(r InboxRecord) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`
		INSERT INTO inbox_messages (id, text, category, priority, status, target_session, created_at, delivered_at, acknowledged_at, session_id, delivered_tool, ack_note)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			target_session = excluded.target_session,
			delivered_at = excluded.delivered_at,
			acknowledged_at = excluded.acknowledged_at,
			session_id = excluded.session_id,
			delivered_tool = excluded.delivered_tool,
			ack_note = excluded.ack_note
	`, r.ID, r.Text, r.Category, r.Priority, r.Status, r.TargetSession, r.CreatedAt, r.DeliveredAt, r.AcknowledgedAt, r.SessionID, r.DeliveredTool, r.AckNote)
	if err != nil {
		s.reportError("upsert_inbox", err)
		return err
	}
	var n int64
	if s.db.QueryRow(`SELECT COUNT(*) FROM inbox_messages`).Scan(&n) == nil {
		s.inboxMessages.Store(n)
	}
	return nil
}

// DeleteInboxMessage removes a persisted guidance message by ID.
func (s *Store) DeleteInboxMessage(id string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM inbox_messages WHERE id = ?`, id)
	if err != nil {
		s.reportError("delete_inbox", err)
		return err
	}
	var n int64
	if s.db.QueryRow(`SELECT COUNT(*) FROM inbox_messages`).Scan(&n) == nil {
		s.inboxMessages.Store(n)
	}
	return nil
}

// ClearInboxMessages deletes acknowledged (or all) persisted guidance messages.
func (s *Store) ClearInboxMessages(onlyAcknowledged bool) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	var err error
	if onlyAcknowledged {
		_, err = s.db.Exec(`DELETE FROM inbox_messages WHERE status = 'acknowledged'`)
	} else {
		_, err = s.db.Exec(`DELETE FROM inbox_messages`)
	}
	if err != nil {
		s.reportError("clear_inbox", err)
		return err
	}
	var n int64
	if s.db.QueryRow(`SELECT COUNT(*) FROM inbox_messages`).Scan(&n) == nil {
		s.inboxMessages.Store(n)
	}
	return nil
}

// ListInboxHistory returns persisted guidance messages and acknowledgements newest-first with optional filters.
func (s *Store) ListInboxHistory(status, sessionID, query string, limit int) ([]InboxRecord, error) {
	if s == nil {
		return []InboxRecord{}, nil
	}
	limit = clampLimit(limit)
	conds, args := buildInboxFilterConds(status, sessionID, query)
	q := `SELECT id, text, category, priority, status, target_session, created_at, delivered_at, acknowledged_at, session_id, delivered_tool, ack_note FROM inbox_messages`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY rowid DESC LIMIT ?"
	args = append(args, limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []InboxRecord{}, nil
	}
	rows, err := s.queryReadCached(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInboxRecords(rows, limit)
}

func buildInboxFilterConds(status, sessionID, query string) ([]string, []any) {
	var conds []string
	var args []any
	if v := strings.TrimSpace(status); v != "" {
		conds = append(conds, "status = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(sessionID); v != "" {
		conds = append(conds, "(session_id = ? OR target_session = ?)")
		args = append(args, v, v)
	}
	if v := strings.TrimSpace(query); v != "" {
		like := "%" + strings.ToLower(v) + "%"
		conds = append(conds, "(LOWER(text) LIKE ? OR LOWER(ack_note) LIKE ? OR LOWER(category) LIKE ? OR LOWER(delivered_tool) LIKE ?)")
		args = append(args, like, like, like, like)
	}
	return conds, args
}

func scanInboxRecords(rows *sql.Rows, limit int) ([]InboxRecord, error) {
	out := make([]InboxRecord, 0, min(limit, 32))
	for rows.Next() {
		var r InboxRecord
		if err := rows.Scan(&r.ID, &r.Text, &r.Category, &r.Priority, &r.Status, &r.TargetSession,
			&r.CreatedAt, &r.DeliveredAt, &r.AcknowledgedAt, &r.SessionID, &r.DeliveredTool, &r.AckNote); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadInboxMessages loads up to limit persisted guidance messages ordered oldest-first.
func (s *Store) LoadInboxMessages(limit int) ([]InboxRecord, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return nil, nil
	}
	rows, err := s.queryReadCached(`
		SELECT id, text, category, priority, status, target_session, created_at, delivered_at, acknowledged_at, session_id, delivered_tool, ack_note
		FROM inbox_messages ORDER BY rowid ASC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InboxRecord
	for rows.Next() {
		var r InboxRecord
		if err := rows.Scan(&r.ID, &r.Text, &r.Category, &r.Priority, &r.Status, &r.TargetSession,
			&r.CreatedAt, &r.DeliveredAt, &r.AcknowledgedAt, &r.SessionID, &r.DeliveredTool, &r.AckNote); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchFiltered runs FTS5 full-text search combined with optional session, tool, target, and error filters.
func (s *Store) SearchFiltered(rawQuery, sessionID, toolName, target string, errorsOnly bool, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	ftsExpr := SanitizeFTS(rawQuery)
	if ftsExpr == "" {
		return s.RecentFiltered(sessionID, toolName, target, errorsOnly, limit)
	}
	limit = clampLimit(limit)
	query, args := buildFilteredSearchQuery(ftsExpr, sessionID, toolName, target, errorsOnly, limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []EntrySummary{}, nil
	}
	rows, err := s.queryReadCached(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEntrySummaries(rows, limit)
}

// RecentFiltered lists recent entries with optional session_id, tool_name, target, and errorsOnly filters.
func (s *Store) RecentFiltered(sessionID, toolName, target string, errorsOnly bool, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	query, args := buildFilteredRecentQuery(sessionID, toolName, target, errorsOnly, limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []EntrySummary{}, nil
	}
	rows, err := s.queryReadCached(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEntrySummaries(rows, limit)
}

func buildFilteredSearchQuery(ftsExpr, sessionID, toolName, target string, errorsOnly bool, limit int) (string, []any) {
	conds := []string{"entries_fts MATCH ?"}
	args := []any{ftsExpr}
	conds, args = appendEntryFilterConds(conds, args, "e.", sessionID, toolName, target, errorsOnly)
	q := `SELECT e.id, e.session_id, e.timestamp_utc, e.tool_name, e.target, e.arguments_json,
		snippet(entries_fts, -1, '[', ']', '...', 24), e.is_error, e.duration_ms, e.elevated,
		e.status, e.decision, e.error_code, e.working_dir, e.cache_hit
		FROM entries_fts CROSS JOIN entries e ON e.id = entries_fts.rowid WHERE ` +
		strings.Join(conds, " AND ") + ` ORDER BY entries_fts.rowid DESC LIMIT ?`
	args = append(args, limit)
	return q, args
}

func buildFilteredRecentQuery(sessionID, toolName, target string, errorsOnly bool, limit int) (string, []any) {
	conds, args := appendEntryFilterConds(nil, nil, "", sessionID, toolName, target, errorsOnly)
	q := `SELECT id, session_id, timestamp_utc, tool_name, target, arguments_json, substr(output_text, 1, 240), is_error, duration_ms, elevated, status, decision, error_code, working_dir, cache_hit FROM entries`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	return q, args
}

func appendEntryFilterConds(conds []string, args []any, prefix, sessionID, toolName, target string, errorsOnly bool) ([]string, []any) {
	if v := strings.TrimSpace(sessionID); v != "" {
		conds = append(conds, prefix+"session_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(toolName); v != "" {
		conds = append(conds, prefix+"tool_name = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(target); v != "" {
		conds = append(conds, prefix+"target = ?")
		args = append(args, v)
	}
	if errorsOnly {
		conds = append(conds, prefix+"is_error = 1")
	}
	return conds, args
}

// ExportJSONL streams full filtered history records as newline-delimited JSON.
func (s *Store) ExportJSONL(w io.Writer, sessionID, toolName, target string, errorsOnly bool, limit int) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.Flush()
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	conds, args := appendEntryFilterConds(nil, nil, "", sessionID, toolName, target, errorsOnly)
	q := `SELECT id, session_id, timestamp_utc, tool_name, target, arguments_json, output_text, is_error, duration_ms, elevated, status, decision, error_code, working_dir, cache_hit FROM entries`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return 0, nil
	}
	rows, err := s.readDB.Query(q, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	return writeJSONLRows(w, rows)
}

func writeJSONLRows(w io.Writer, rows *sql.Rows) (int, error) {
	enc := json.NewEncoder(w)
	count := 0
	for rows.Next() {
		var r EntryRecord
		var isErr, elev, cacheHit int
		if err := rows.Scan(
			&r.ID, &r.SessionID, &r.TimestampUTC, &r.ToolName, &r.Target, &r.ArgumentsJSON, &r.OutputText,
			&isErr, &r.DurationMs, &elev, &r.Status, &r.Decision, &r.ErrorCode, &r.WorkingDir, &cacheHit,
		); err != nil {
			return count, err
		}
		r.IsError = isErr != 0
		r.Elevated = elev != 0
		r.CacheHit = cacheHit != 0
		if err := enc.Encode(r); err != nil {
			return count, err
		}
		count++
	}
	return count, rows.Err()
}
