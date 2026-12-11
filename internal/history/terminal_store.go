package history

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TerminalChunkRecord represents one persisted plain-text terminal output chunk.
type TerminalChunkRecord struct {
	ID           int64  `json:"id"`
	SessionID    string `json:"session_id"`
	TimestampUTC string `json:"timestamp_utc"`
	Text         string `json:"text"`
}

// TerminalSessionRecord stores metadata for a persisted interactive terminal session.
type TerminalSessionRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Kind      string `json:"kind"`
	Profile   string `json:"profile,omitempty"`
	Host      string `json:"host,omitempty"`
	Command   string `json:"command"`
	CWD       string `json:"cwd,omitempty"`
	Status    string `json:"status"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
	StartedAt string `json:"started_at"`
	UpdatedAt string `json:"updated_at"`
}

// TerminalChunkHit represents a searchable persisted terminal transcript hit.
type TerminalChunkHit struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name,omitempty"`
	Kind      string `json:"kind"`
	Profile   string `json:"profile,omitempty"`
	Command   string `json:"command"`
	Timestamp string `json:"timestamp"`
	Snippet   string `json:"snippet"`
}

func initTerminalSchema(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS terminal_sessions (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL,
			profile TEXT NOT NULL DEFAULT '',
			host TEXT NOT NULL DEFAULT '',
			command TEXT NOT NULL DEFAULT '',
			cwd TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'running',
			exit_code INTEGER,
			cols INTEGER NOT NULL DEFAULT 120,
			rows INTEGER NOT NULL DEFAULT 40,
			started_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS terminal_chunks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			timestamp_utc TEXT NOT NULL,
			text TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_term_chunks_sess ON terminal_chunks(session_id, id DESC);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS terminal_chunks_fts USING fts5(
			session_id, text, content='terminal_chunks', content_rowid='id'
		);`,
		`CREATE TRIGGER IF NOT EXISTS terminal_chunks_ai AFTER INSERT ON terminal_chunks BEGIN
			INSERT INTO terminal_chunks_fts(rowid, session_id, text) VALUES (new.id, new.session_id, new.text);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS terminal_chunks_ad AFTER DELETE ON terminal_chunks BEGIN
			INSERT INTO terminal_chunks_fts(terminal_chunks_fts, rowid, session_id, text) VALUES ('delete', old.id, old.session_id, old.text);
		END;`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("init terminal schema: %w", err)
		}
	}
	return nil
}

// UpsertTerminalSession persists terminal session metadata into history.db.
func (s *Store) UpsertTerminalSession(r TerminalSessionRecord) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	var exitVal any
	if r.ExitCode != nil {
		exitVal = *r.ExitCode
	}
	_, err := s.db.Exec(`
		INSERT INTO terminal_sessions (id, name, kind, profile, host, command, cwd, status, exit_code, cols, rows, started_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			cwd = CASE WHEN excluded.cwd != '' THEN excluded.cwd ELSE terminal_sessions.cwd END,
			status = excluded.status,
			exit_code = COALESCE(excluded.exit_code, terminal_sessions.exit_code),
			cols = excluded.cols,
			rows = excluded.rows,
			updated_at = excluded.updated_at
	`, r.ID, r.Name, r.Kind, r.Profile, r.Host, r.Command, r.CWD, r.Status, exitVal, r.Cols, r.Rows, r.StartedAt, r.UpdatedAt)
	if err != nil {
		s.reportError("upsert_terminal_session", err)
		return err
	}
	var n int64
	if s.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&n) == nil {
		s.termSessions.Store(n)
	}
	return nil
}

// AppendTerminalChunk stores a redacted plain-text transcript chunk for FTS5 search and recovery.
func (s *Store) AppendTerminalChunk(sessionID, tsUTC, text string) error {
	if s == nil || strings.TrimSpace(text) == "" {
		return nil
	}
	if s.cfg.RedactSecrets && s.scrubFn != nil {
		text = s.scrubFn(text)
	}
	if len(text) > 32768 {
		text = text[len(text)-32768:]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO terminal_chunks (session_id, timestamp_utc, text) VALUES (?, ?, ?)`, sessionID, tsUTC, text)
	if err != nil {
		s.reportError("append_terminal_chunk", err)
		return err
	}
	s.termChunks.Add(1)
	return nil
}

// ReconcileStaleRunningSessions marks persisted terminal sessions left as 'running'
// from a prior crashed/restarted server process as 'interrupted'.
func (s *Store) ReconcileStaleRunningSessions() (int64, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, nil
	}
	res, err := s.db.Exec(`UPDATE terminal_sessions SET status = 'interrupted', updated_at = ? WHERE status = 'running'`,
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		s.reportError("reconcile_terminals", err)
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReadTerminalTranscript returns persisted metadata and chronological transcript chunks for one session.
func (s *Store) ReadTerminalTranscript(sessionID string, limit int) (TerminalSessionRecord, []TerminalChunkRecord, error) {
	if s == nil {
		return TerminalSessionRecord{}, nil, fmt.Errorf("history store is disabled")
	}
	limit = clampLimit(limit)
	rec, ok, err := s.GetTerminalSession(sessionID)
	if err != nil {
		return TerminalSessionRecord{}, nil, err
	}
	if !ok {
		return TerminalSessionRecord{}, nil, fmt.Errorf("terminal session %q not found in history", sessionID)
	}
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return rec, nil, nil
	}
	rows, err := s.queryReadCached(`
		SELECT id, session_id, timestamp_utc, text
		FROM terminal_chunks WHERE session_id = ?
		ORDER BY id DESC LIMIT ?
	`, sessionID, limit)
	if err != nil {
		return rec, nil, err
	}
	defer rows.Close()
	chunks := make([]TerminalChunkRecord, 0, min(limit, 32))
	for rows.Next() {
		var c TerminalChunkRecord
		if err := rows.Scan(&c.ID, &c.SessionID, &c.TimestampUTC, &c.Text); err != nil {
			return rec, nil, err
		}
		chunks = append(chunks, c)
	}
	slices.Reverse(chunks)
	return rec, chunks, rows.Err()
}

// ListTerminalSessions returns recent persisted terminal sessions ordered newest first.
func (s *Store) ListTerminalSessions(limit int) ([]TerminalSessionRecord, error) {
	if s == nil {
		return []TerminalSessionRecord{}, nil
	}
	limit = clampLimit(limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []TerminalSessionRecord{}, nil
	}
	rows, err := s.queryReadCached(`
		SELECT id, name, kind, profile, host, command, cwd, status, exit_code, cols, rows, started_at, updated_at
		FROM terminal_sessions ORDER BY updated_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TerminalSessionRecord, 0, min(limit, 32))
	for rows.Next() {
		r, err := scanTerminalSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTerminalSession retrieves one persisted terminal session by ID.
func (s *Store) GetTerminalSession(id string) (TerminalSessionRecord, bool, error) {
	if s == nil {
		return TerminalSessionRecord{}, false, nil
	}
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return TerminalSessionRecord{}, false, nil
	}
	row := s.readDB.QueryRow(`
		SELECT id, name, kind, profile, host, command, cwd, status, exit_code, cols, rows, started_at, updated_at
		FROM terminal_sessions WHERE id = ?
	`, id)
	var r TerminalSessionRecord
	var exitCode sql.NullInt64
	if err := row.Scan(&r.ID, &r.Name, &r.Kind, &r.Profile, &r.Host, &r.Command, &r.CWD, &r.Status, &exitCode, &r.Cols, &r.Rows, &r.StartedAt, &r.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return TerminalSessionRecord{}, false, nil
		}
		return TerminalSessionRecord{}, false, err
	}
	if exitCode.Valid {
		v := int(exitCode.Int64)
		r.ExitCode = &v
	}
	return r, true, nil
}

// SearchTerminalHistory performs FTS5 search across persisted terminal transcript chunks.
func (s *Store) SearchTerminalHistory(rawQuery string, limit int) ([]TerminalChunkHit, error) {
	if s == nil {
		return []TerminalChunkHit{}, nil
	}
	ftsExpr := SanitizeFTS(rawQuery)
	if ftsExpr == "" {
		return []TerminalChunkHit{}, nil
	}
	limit = clampLimit(limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []TerminalChunkHit{}, nil
	}
	rows, err := s.queryReadCached(`
		SELECT c.session_id, COALESCE(ts.name, ''), COALESCE(ts.kind, ''), COALESCE(ts.profile, ''), COALESCE(ts.command, ''),
		       c.timestamp_utc, snippet(terminal_chunks_fts, 1, '[', ']', '...', 24)
		FROM terminal_chunks_fts
		CROSS JOIN terminal_chunks c ON c.id = terminal_chunks_fts.rowid
		LEFT JOIN terminal_sessions ts ON ts.id = c.session_id
		WHERE terminal_chunks_fts MATCH ?
		ORDER BY terminal_chunks_fts.rowid DESC
		LIMIT ?
	`, ftsExpr, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TerminalChunkHit, 0, min(limit, 32))
	for rows.Next() {
		var h TerminalChunkHit
		if err := rows.Scan(&h.SessionID, &h.Name, &h.Kind, &h.Profile, &h.Command, &h.Timestamp, &h.Snippet); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func scanTerminalSession(rows *sql.Rows) (TerminalSessionRecord, error) {
	var r TerminalSessionRecord
	var exitCode sql.NullInt64
	if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Profile, &r.Host, &r.Command, &r.CWD, &r.Status, &exitCode, &r.Cols, &r.Rows, &r.StartedAt, &r.UpdatedAt); err != nil {
		return TerminalSessionRecord{}, err
	}
	if exitCode.Valid {
		v := int(exitCode.Int64)
		r.ExitCode = &v
	}
	return r, nil
}
