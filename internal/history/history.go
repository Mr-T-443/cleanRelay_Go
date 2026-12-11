// Package history provides persistent SQLite WAL + FTS5 storage for MCP sessions,
// tool calls, arguments, and redacted outputs.
package history

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/config"
)

const (
	defaultQueryLimit  = 25
	maxQueryLimit      = 200
	defaultMaxOutBytes = 256 * 1024
	maxTerminalChunks  = 50_000
	pruneEveryNInserts = 500
	asyncQueueCap      = 2048
	asyncMaxBatch      = 256
	asyncCoalesceWait  = 4 * time.Millisecond
	maxCachedStmts     = 32
)

// SessionRecord captures metadata for an AI client session.
type SessionRecord struct {
	SessionID     string `json:"session_id"`
	ClientName    string `json:"client_name"`
	ClientVersion string `json:"client_version"`
	Hostname      string `json:"hostname"`
	InitialCWD    string `json:"initial_cwd"`
	CreatedAt     string `json:"created_at,omitempty"`
	LastSeenAt    string `json:"last_seen_at,omitempty"`
	CallCount     int64  `json:"call_count,omitempty"`
}

// EntryRecord represents a single persisted tool execution.
type EntryRecord struct {
	ID            int64  `json:"id"`
	SessionID     string `json:"session_id"`
	TimestampUTC  string `json:"timestamp_utc"`
	ToolName      string `json:"tool_name"`
	Target        string `json:"target"`
	ArgumentsJSON string `json:"arguments_json"`
	OutputText    string `json:"output_text"`
	IsError       bool   `json:"is_error"`
	DurationMs    int64  `json:"duration_ms"`
	Elevated      bool   `json:"elevated"`
	Status        string `json:"status,omitempty"`
	Decision      string `json:"decision,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	WorkingDir    string `json:"working_dir,omitempty"`
	CacheHit      bool   `json:"cache_hit,omitempty"`
}

// EntrySummary is a compact representation returned in list/search views.
type EntrySummary struct {
	ID            int64  `json:"id"`
	SessionID     string `json:"session_id"`
	TimestampUTC  string `json:"timestamp_utc"`
	ToolName      string `json:"tool_name"`
	Target        string `json:"target"`
	ArgumentsJSON string `json:"arguments_json"`
	Snippet       string `json:"snippet"`
	IsError       bool   `json:"is_error"`
	DurationMs    int64  `json:"duration_ms"`
	Elevated      bool   `json:"elevated"`
	Status        string `json:"status,omitempty"`
	Decision      string `json:"decision,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	WorkingDir    string `json:"working_dir,omitempty"`
	CacheHit      bool   `json:"cache_hit,omitempty"`
}

// Stats holds aggregate counts and storage size for the history database.
type Stats struct {
	Enabled          bool   `json:"enabled"`
	DBPath           string `json:"db_path"`
	TotalSessions    int64  `json:"total_sessions"`
	TotalEntries     int64  `json:"total_entries"`
	ErrorEntries     int64  `json:"error_entries"`
	ElevatedCount    int64  `json:"elevated_count"`
	WriteErrors      int64  `json:"write_errors"`
	TerminalSessions int64  `json:"terminal_sessions"`
	TerminalChunks   int64  `json:"terminal_chunks"`
	InboxMessages    int64  `json:"inbox_messages"`
	DBBytes          int64  `json:"db_bytes"`
}

type asyncWriteItem struct {
	rec   EntryRecord
	flush chan struct{}
}

// Store manages the SQLite WAL + FTS5 history database with async micro-batched commits.
type Store struct {
	mu              sync.Mutex
	closeMu         sync.RWMutex
	db              *sql.DB
	readDB          *sql.DB
	dbPath          string
	cfg             config.HistoryConfig
	scrubFn         func(string) string
	inserts         int64
	totalSessions   atomic.Int64
	totalEntries    atomic.Int64
	errorEntries    atomic.Int64
	elevatedCount   atomic.Int64
	writeErrors     atomic.Int64
	termSessions    atomic.Int64
	termChunks      atomic.Int64
	inboxMessages   atomic.Int64
	dbBytes         atomic.Int64
	dbStatAtNs      atomic.Int64
	statRefreshing  atomic.Bool
	onErr           atomic.Pointer[func(string, error)]
	knownSessions   map[string]struct{}
	stmtInsertEntry *sql.Stmt
	stmtBumpSession *sql.Stmt
	stmtSearchFTS   *sql.Stmt
	stmtReadEntry   *sql.Stmt
	readStmtMu      sync.RWMutex
	readStmts       map[string]*sql.Stmt
	writeCh         chan asyncWriteItem
	writerDone      chan struct{}
	pendingWrites   atomic.Int64
	closed          bool
}

// Open initializes the SQLite database at cfg.DBPath (or <homeDir>/history.db).
func Open(homeDir string, cfg config.HistoryConfig, scrubFn func(string) string) (*Store, error) {
	if !cfg.Enabled || !sqliteAvailable {
		return nil, nil
	}
	dbPath := strings.TrimSpace(cfg.DBPath)
	if dbPath == "" {
		dbPath = filepath.Join(homeDir, "history.db")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create history dir: %w", err)
	}
	dsn := dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=wal_autocheckpoint(2000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)&_pragma=mmap_size(67108864)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open history db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := initSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)
	readDB, err := openReadPool(dbPath)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if cfg.MaxOutputStoreBytes <= 0 {
		cfg.MaxOutputStoreBytes = defaultMaxOutBytes
	}
	s := &Store{
		db:            db,
		readDB:        readDB,
		dbPath:        dbPath,
		cfg:           cfg,
		scrubFn:       scrubFn,
		knownSessions: make(map[string]struct{}, 16),
		readStmts:     make(map[string]*sql.Stmt, 8),
	}
	if err := s.prepareStatements(); err != nil {
		_ = s.Close()
		return nil, err
	}
	s.refreshCountersLocked()
	s.writeCh = make(chan asyncWriteItem, asyncQueueCap)
	s.writerDone = make(chan struct{})
	go s.writerLoop()
	return s, nil
}

func openReadPool(dbPath string) (*sql.DB, error) {
	readDSN := dbPath + "?_pragma=busy_timeout(5000)&_pragma=query_only(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-4000)&_pragma=mmap_size(67108864)"
	rdb, err := sql.Open("sqlite", readDSN)
	if err != nil {
		return nil, fmt.Errorf("open history read pool: %w", err)
	}
	conns := max(2, min(runtime.NumCPU(), 4))
	rdb.SetMaxOpenConns(conns)
	rdb.SetMaxIdleConns(conns)
	return rdb, nil
}

// SetErrorCallback registers a non-blocking callback invoked whenever a history write fails.
func (s *Store) SetErrorCallback(fn func(op string, err error)) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onErr.Store(nil)
		return
	}
	s.onErr.Store(&fn)
}

func (s *Store) reportError(op string, err error) {
	if err == nil || s == nil {
		return
	}
	s.writeErrors.Add(1)
	if fn := s.onErr.Load(); fn != nil && *fn != nil {
		(*fn)(op, err)
	}
}

func (s *Store) refreshCountersLocked() {
	if s.db == nil {
		return
	}
	var sessions, entries, errs, elev, tSess, tChunks, inboxN int64
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(is_error), 0), COALESCE(SUM(elevated), 0) FROM entries`).
		Scan(&entries, &errs, &elev)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions`).Scan(&tSess)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM terminal_chunks`).Scan(&tChunks)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_messages`).Scan(&inboxN)
	s.totalSessions.Store(sessions)
	s.totalEntries.Store(entries)
	s.errorEntries.Store(errs)
	s.elevatedCount.Store(elev)
	s.termSessions.Store(tSess)
	s.termChunks.Store(tChunks)
	s.inboxMessages.Store(inboxN)
	s.loadKnownSessionsLocked()
	if info, err := os.Stat(s.dbPath); err == nil {
		s.dbBytes.Store(info.Size())
		s.dbStatAtNs.Store(time.Now().UnixNano())
	}
}

func (s *Store) loadKnownSessionsLocked() {
	rows, err := s.db.Query(`SELECT session_id FROM sessions LIMIT 4096`)
	if err != nil {
		return
	}
	defer rows.Close()
	clear(s.knownSessions)
	for rows.Next() {
		var sid string
		if rows.Scan(&sid) == nil && sid != "" {
			s.knownSessions[sid] = struct{}{}
		}
	}
}

func (s *Store) prepareStatements() error {
	var err error
	if s.stmtInsertEntry, err = s.db.Prepare(`
		INSERT INTO entries (session_id, timestamp_utc, tool_name, target, arguments_json, output_text, is_error, duration_ms, elevated, status, decision, error_code, working_dir, cache_hit)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`); err != nil {
		return fmt.Errorf("prepare insert entry: %w", err)
	}
	if s.stmtBumpSession, err = s.db.Prepare(`
		INSERT INTO sessions (session_id, client_name, client_version, hostname, initial_cwd, created_at, last_seen_at, call_count)
		VALUES (?, '', '', '', '', ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			last_seen_at = excluded.last_seen_at,
			call_count = sessions.call_count + excluded.call_count
	`); err != nil {
		return fmt.Errorf("prepare bump session: %w", err)
	}
	if s.stmtSearchFTS, err = s.readDB.Prepare(`
		SELECT e.id, e.session_id, e.timestamp_utc, e.tool_name, e.target, e.arguments_json,
		       snippet(entries_fts, -1, '[', ']', '...', 24),
		       e.is_error, e.duration_ms, e.elevated,
		       e.status, e.decision, e.error_code, e.working_dir, e.cache_hit
		FROM entries_fts
		CROSS JOIN entries e ON e.id = entries_fts.rowid
		WHERE entries_fts MATCH ?
		ORDER BY entries_fts.rowid DESC
		LIMIT ?
	`); err != nil {
		return fmt.Errorf("prepare search fts: %w", err)
	}
	if s.stmtReadEntry, err = s.readDB.Prepare(`
		SELECT id, session_id, timestamp_utc, tool_name, target, arguments_json, output_text, is_error, duration_ms, elevated,
		       status, decision, error_code, working_dir, cache_hit
		FROM entries WHERE id = ?
	`); err != nil {
		return fmt.Errorf("prepare read entry: %w", err)
	}
	return nil
}

// Close flushes pending async writes and releases prepared statements and SQLite connections.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	ch := s.writeCh
	done := s.writerDone
	if ch != nil {
		close(ch)
	}
	s.closeMu.Unlock()

	if ch != nil && done != nil {
		<-done
	}

	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeStatementsLocked()
	if s.readDB != nil {
		_ = s.readDB.Close()
		s.readDB = nil
	}
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *Store) closeStatementsLocked() {
	for _, st := range []*sql.Stmt{s.stmtInsertEntry, s.stmtBumpSession, s.stmtSearchFTS, s.stmtReadEntry} {
		if st != nil {
			_ = st.Close()
		}
	}
	s.readStmtMu.Lock()
	for k, st := range s.readStmts {
		if st != nil {
			_ = st.Close()
		}
		delete(s.readStmts, k)
	}
	s.readStmtMu.Unlock()
	s.stmtInsertEntry, s.stmtBumpSession, s.stmtSearchFTS, s.stmtReadEntry = nil, nil, nil, nil
}

// RecordCallAsync queues a tool execution for micro-batched SQLite WAL commit without
// blocking the MCP response hot path. Falls back to synchronous commit if the buffer is full.
func (s *Store) RecordCallAsync(rec EntryRecord) {
	if s == nil {
		return
	}
	prepared := s.prepareRecord(rec)
	s.closeMu.RLock()
	if s.closed || s.writeCh == nil {
		s.closeMu.RUnlock()
		return
	}
	queued := false
	select {
	case s.writeCh <- asyncWriteItem{rec: prepared}:
		s.pendingWrites.Add(1)
		queued = true
	default:
	}
	s.closeMu.RUnlock()
	if !queued {
		if _, err := s.RecordCall(prepared); err != nil {
			s.reportError("record_call_fallback", err)
		}
	}
}

// Flush blocks until all previously queued async history records are committed.
// Fast-paths to zero allocations when no async writes are pending.
func (s *Store) Flush() {
	if s == nil || s.pendingWrites.Load() == 0 {
		return
	}
	s.closeMu.RLock()
	if s.closed || s.writeCh == nil {
		s.closeMu.RUnlock()
		return
	}
	done := make(chan struct{})
	s.writeCh <- asyncWriteItem{flush: done}
	s.closeMu.RUnlock()
	<-done
}

func (s *Store) writerLoop() {
	defer close(s.writerDone)
	batch := make([]EntryRecord, 0, asyncMaxBatch)
	var flushes []chan struct{}
	timer := time.NewTimer(asyncCoalesceWait)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	for item := range s.writeCh {
		batch, flushes = appendAsyncItem(batch, flushes, item)
		batch, flushes = drainQueuedAsync(s.writeCh, batch, flushes, timer)
		if len(batch) > 0 {
			s.commitBatch(batch)
			s.pendingWrites.Add(-int64(len(batch)))
			batch = batch[:0]
		}
		for _, f := range flushes {
			close(f)
		}
		flushes = flushes[:0]
	}
}

func appendAsyncItem(batch []EntryRecord, flushes []chan struct{}, item asyncWriteItem) ([]EntryRecord, []chan struct{}) {
	if item.flush != nil {
		return batch, append(flushes, item.flush)
	}
	return append(batch, item.rec), flushes
}

func drainQueuedAsync(ch chan asyncWriteItem, batch []EntryRecord, flushes []chan struct{}, timer *time.Timer) ([]EntryRecord, []chan struct{}) {
	for len(batch) < asyncMaxBatch {
		select {
		case next, ok := <-ch:
			if !ok {
				return batch, flushes
			}
			batch, flushes = appendAsyncItem(batch, flushes, next)
		default:
			if len(flushes) > 0 || len(batch) >= asyncMaxBatch {
				return batch, flushes
			}
			return coalesceAsync(ch, batch, flushes, timer)
		}
	}
	return batch, flushes
}

func coalesceAsync(ch chan asyncWriteItem, batch []EntryRecord, flushes []chan struct{}, timer *time.Timer) ([]EntryRecord, []chan struct{}) {
	timer.Reset(asyncCoalesceWait)
	for len(batch) < asyncMaxBatch && len(flushes) == 0 {
		select {
		case next, ok := <-ch:
			if !ok {
				stopTimerDrain(timer)
				return batch, flushes
			}
			batch, flushes = appendAsyncItem(batch, flushes, next)
		case <-timer.C:
			return batch, flushes
		}
	}
	stopTimerDrain(timer)
	return batch, flushes
}

func stopTimerDrain(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func (s *Store) commitBatch(batch []EntryRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil || len(batch) == 0 {
		return
	}
	committed := len(batch)
	if err := s.execBatchTxLocked(batch); err != nil {
		s.reportError("commit_batch", err)
		committed = s.commitBatchIndividuallyLocked(batch)
	} else {
		for _, r := range batch {
			s.bumpEntryCountersLocked(r.IsError, r.Elevated, r.SessionID)
		}
	}
	if committed == 0 {
		return
	}
	prevBucket := s.inserts / pruneEveryNInserts
	s.inserts += int64(committed)
	if s.inserts/pruneEveryNInserts > prevBucket {
		s.pruneLocked()
	}
}

func (s *Store) commitBatchIndividuallyLocked(batch []EntryRecord) int {
	okCount := 0
	for _, r := range batch {
		if _, err := s.insertCallTxLocked(r, r.TimestampUTC, r.Target, r.ArgumentsJSON, r.OutputText); err != nil {
			s.reportError("commit_single", err)
			continue
		}
		s.bumpEntryCountersLocked(r.IsError, r.Elevated, r.SessionID)
		okCount++
	}
	return okCount
}

type sessionBumpAgg struct {
	ts    string
	count int64
}

func (s *Store) execBatchTxLocked(batch []EntryRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	ins := tx.Stmt(s.stmtInsertEntry)
	bump := tx.Stmt(s.stmtBumpSession)
	sessAgg := make(map[string]sessionBumpAgg, 4)
	for _, r := range batch {
		if _, err := ins.Exec(
			r.SessionID, r.TimestampUTC, r.ToolName, r.Target, r.ArgumentsJSON, r.OutputText,
			boolToInt(r.IsError), r.DurationMs, boolToInt(r.Elevated),
			r.Status, r.Decision, r.ErrorCode, r.WorkingDir, boolToInt(r.CacheHit),
		); err != nil {
			_ = tx.Rollback()
			return err
		}
		if r.SessionID != "" {
			cur := sessAgg[r.SessionID]
			cur.ts = r.TimestampUTC
			cur.count++
			sessAgg[r.SessionID] = cur
		}
	}
	for sid, agg := range sessAgg {
		if _, err := bump.Exec(sid, agg.ts, agg.ts, agg.count); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) bumpEntryCountersLocked(isErr, elevated bool, sessionID string) {
	s.totalEntries.Add(1)
	if isErr {
		s.errorEntries.Add(1)
	}
	if elevated {
		s.elevatedCount.Add(1)
	}
	s.trackSessionCountLocked(sessionID)
}

func (s *Store) trackSessionCountLocked(sessionID string) {
	if sessionID == "" {
		return
	}
	if _, seen := s.knownSessions[sessionID]; seen {
		return
	}
	if len(s.knownSessions) < 4096 {
		s.knownSessions[sessionID] = struct{}{}
	}
	s.totalSessions.Add(1)
}

func (s *Store) prepareRecord(rec EntryRecord) EntryRecord {
	if rec.TimestampUTC == "" {
		rec.TimestampUTC = time.Now().UTC().Format(time.RFC3339)
	}
	if strings.TrimSpace(rec.Target) == "" {
		rec.Target = "local"
	} else {
		rec.Target = strings.TrimSpace(rec.Target)
	}
	rec.ArgumentsJSON = s.cleanText(rec.ArgumentsJSON, 16*1024)
	rec.OutputText = s.cleanText(rec.OutputText, s.cfg.MaxOutputStoreBytes)
	return rec
}

func initSchema(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			session_id TEXT PRIMARY KEY,
			client_name TEXT NOT NULL DEFAULT '',
			client_version TEXT NOT NULL DEFAULT '',
			hostname TEXT NOT NULL DEFAULT '',
			initial_cwd TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			last_seen_at TEXT NOT NULL,
			call_count INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS entries (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL,
			timestamp_utc TEXT NOT NULL,
			tool_name TEXT NOT NULL,
			target TEXT NOT NULL DEFAULT 'local',
			arguments_json TEXT NOT NULL DEFAULT '{}',
			output_text TEXT NOT NULL DEFAULT '',
			is_error INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			elevated INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			decision TEXT NOT NULL DEFAULT '',
			error_code TEXT NOT NULL DEFAULT '',
			working_dir TEXT NOT NULL DEFAULT '',
			cache_hit INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE INDEX IF NOT EXISTS idx_entries_session ON entries(session_id, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_entries_tool ON entries(tool_name, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_entries_ts ON entries(timestamp_utc DESC);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS entries_fts USING fts5(
			tool_name, target, arguments_json, output_text,
			content='entries', content_rowid='id'
		);`,
		`CREATE TRIGGER IF NOT EXISTS entries_ai AFTER INSERT ON entries BEGIN
			INSERT INTO entries_fts(rowid, tool_name, target, arguments_json, output_text)
			VALUES (new.id, new.tool_name, new.target, new.arguments_json, new.output_text);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS entries_ad AFTER DELETE ON entries BEGIN
			INSERT INTO entries_fts(entries_fts, rowid, tool_name, target, arguments_json, output_text)
			VALUES('delete', old.id, old.tool_name, old.target, old.arguments_json, old.output_text);
		END;`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("init history schema: %w", err)
		}
	}
	if err := initInboxSchema(db); err != nil {
		return err
	}
	if err := initTerminalSchema(db); err != nil {
		return err
	}
	if err := migrateSessionsSchema(db); err != nil {
		return err
	}
	return migrateEntriesSchema(db)
}

func migrateEntriesSchema(db *sql.DB) error {
	cols, err := tableColumns(db, "entries")
	if err != nil {
		return err
	}
	if !cols["session_id"] {
		return nil
	}
	additions := [][2]string{
		{"status", "TEXT NOT NULL DEFAULT ''"},
		{"decision", "TEXT NOT NULL DEFAULT ''"},
		{"error_code", "TEXT NOT NULL DEFAULT ''"},
		{"working_dir", "TEXT NOT NULL DEFAULT ''"},
		{"cache_hit", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, col := range additions {
		if !cols[col[0]] {
			q := fmt.Sprintf("ALTER TABLE entries ADD COLUMN %s %s", col[0], col[1])
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("migrate entries column %s: %w", col[0], err)
			}
		}
	}
	return nil
}

func migrateSessionsSchema(db *sql.DB) error {
	cols, err := tableColumns(db, "sessions")
	if err != nil {
		return err
	}
	renames := [][2]string{
		{"started_at_utc", "created_at"},
		{"last_seen_at_utc", "last_seen_at"},
	}
	for _, r := range renames {
		if cols[r[0]] && !cols[r[1]] {
			q := fmt.Sprintf("ALTER TABLE sessions RENAME COLUMN %s TO %s", r[0], r[1])
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("migrate sessions column %s: %w", r[0], err)
			}
		}
	}
	return nil
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("scan %s schema: %w", table, err)
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

// UpsertSession creates or refreshes a session record.
func (s *Store) UpsertSession(rec SessionRecord) error {
	if s == nil || rec.SessionID == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(`
		INSERT INTO sessions (session_id, client_name, client_version, hostname, initial_cwd, created_at, last_seen_at, call_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(session_id) DO UPDATE SET
			client_name = CASE WHEN excluded.client_name != '' THEN excluded.client_name ELSE sessions.client_name END,
			client_version = CASE WHEN excluded.client_version != '' THEN excluded.client_version ELSE sessions.client_version END,
			hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE sessions.hostname END,
			initial_cwd = CASE WHEN excluded.initial_cwd != '' THEN excluded.initial_cwd ELSE sessions.initial_cwd END,
			last_seen_at = excluded.last_seen_at
	`, rec.SessionID, rec.ClientName, rec.ClientVersion, rec.Hostname, rec.InitialCWD, now, now)
	if err != nil {
		s.reportError("upsert_session", err)
		return err
	}
	s.trackSessionCountLocked(rec.SessionID)
	return nil
}

// RecordCall persists a tool invocation with redaction and bounded output size.
func (s *Store) RecordCall(rec EntryRecord) (int64, error) {
	if s == nil {
		return 0, nil
	}
	ts := rec.TimestampUTC
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	target := strings.TrimSpace(rec.Target)
	if target == "" {
		target = "local"
	}
	args := s.cleanText(rec.ArgumentsJSON, 16*1024)
	out := s.cleanText(rec.OutputText, s.cfg.MaxOutputStoreBytes)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, nil
	}
	id, err := s.insertCallTxLocked(rec, ts, target, args, out)
	if err != nil {
		s.reportError("record_call", err)
		return 0, err
	}
	s.bumpEntryCountersLocked(rec.IsError, rec.Elevated, rec.SessionID)
	s.inserts++
	if s.inserts%pruneEveryNInserts == 0 {
		s.pruneLocked()
	}
	return id, nil
}

func (s *Store) insertCallTxLocked(rec EntryRecord, ts, target, args, out string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	res, err := tx.Stmt(s.stmtInsertEntry).Exec(
		rec.SessionID, ts, rec.ToolName, target, args, out,
		boolToInt(rec.IsError), rec.DurationMs, boolToInt(rec.Elevated),
		rec.Status, rec.Decision, rec.ErrorCode, rec.WorkingDir, boolToInt(rec.CacheHit),
	)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	id, _ := res.LastInsertId()
	if rec.SessionID != "" {
		if _, sErr := tx.Stmt(s.stmtBumpSession).Exec(rec.SessionID, ts, ts, 1); sErr != nil {
			_ = tx.Rollback()
			return 0, sErr
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) cleanText(raw string, maxBytes int) string {
	if s.cfg.RedactSecrets && s.scrubFn != nil && raw != "" {
		raw = s.scrubFn(raw)
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		return raw[:maxBytes] + "\n...[truncated]"
	}
	return raw
}

func (s *Store) pruneLocked() {
	pruned := s.pruneEntriesLocked()
	if s.pruneTerminalsLocked() {
		pruned = true
	}
	if pruned {
		s.refreshCountersLocked()
	}
}

func (s *Store) pruneEntriesLocked() bool {
	pruned := false
	if s.cfg.RetentionDays > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -s.cfg.RetentionDays).Format(time.RFC3339)
		if res, err := s.db.Exec(`DELETE FROM entries WHERE timestamp_utc < ?`, cutoff); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned = true
			}
		}
	}
	if s.cfg.MaxEntries > 0 && s.totalEntries.Load() > int64(s.cfg.MaxEntries) {
		if res, err := s.db.Exec(`
			DELETE FROM entries WHERE id <= (
				SELECT id FROM entries ORDER BY id DESC LIMIT 1 OFFSET ?
			)
		`, s.cfg.MaxEntries); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned = true
			}
		}
	}
	return pruned
}

func (s *Store) pruneTerminalsLocked() bool {
	pruned := false
	if s.cfg.RetentionDays > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -s.cfg.RetentionDays).Format(time.RFC3339)
		if res, err := s.db.Exec(`DELETE FROM terminal_chunks WHERE timestamp_utc < ?`, cutoff); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned = true
			}
		}
		if res, err := s.db.Exec(`DELETE FROM terminal_sessions WHERE status != 'running' AND updated_at < ?`, cutoff); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned = true
			}
		}
	}
	if s.termChunks.Load() > maxTerminalChunks {
		if res, err := s.db.Exec(`
			DELETE FROM terminal_chunks WHERE id <= (
				SELECT id FROM terminal_chunks ORDER BY id DESC LIMIT 1 OFFSET ?
			)
		`, maxTerminalChunks); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				pruned = true
			}
		}
	}
	return pruned
}

// Sessions lists recent sessions ordered by last activity descending.
func (s *Store) Sessions(limit int) ([]SessionRecord, error) {
	if s == nil {
		return []SessionRecord{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil {
		return []SessionRecord{}, nil
	}
	rows, err := s.queryReadCached(`
		SELECT session_id, client_name, client_version, hostname, initial_cwd, created_at, last_seen_at, call_count
		FROM sessions ORDER BY last_seen_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SessionRecord, 0, min(limit, 32))
	for rows.Next() {
		out = append(out, SessionRecord{})
		r := &out[len(out)-1]
		if err := rows.Scan(&r.SessionID, &r.ClientName, &r.ClientVersion, &r.Hostname, &r.InitialCWD, &r.CreatedAt, &r.LastSeenAt, &r.CallCount); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

// Recent lists recent entries with optional session_id, tool_name, and target filters.
func (s *Store) Recent(sessionID, toolName, target string, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	limit = clampLimit(limit)
	query, args := buildRecentQuery(sessionID, toolName, target, limit)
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

func (s *Store) queryReadCached(query string, args ...any) (*sql.Rows, error) {
	s.readStmtMu.RLock()
	st, ok := s.readStmts[query]
	s.readStmtMu.RUnlock()
	if ok {
		return st.Query(args...)
	}
	s.readStmtMu.Lock()
	if st, ok = s.readStmts[query]; ok {
		s.readStmtMu.Unlock()
		return st.Query(args...)
	}
	if len(s.readStmts) < maxCachedStmts {
		if prepared, err := s.readDB.Prepare(query); err == nil {
			s.readStmts[query] = prepared
			s.readStmtMu.Unlock()
			return prepared.Query(args...)
		}
	}
	s.readStmtMu.Unlock()
	return s.readDB.Query(query, args...)
}

func buildRecentQuery(sessionID, toolName, target string, limit int) (string, []any) {
	var conds []string
	var args []any
	if v := strings.TrimSpace(sessionID); v != "" {
		conds = append(conds, "session_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(toolName); v != "" {
		conds = append(conds, "tool_name = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(target); v != "" {
		conds = append(conds, "target = ?")
		args = append(args, v)
	}
	q := `SELECT id, session_id, timestamp_utc, tool_name, target, arguments_json, substr(output_text, 1, 240), is_error, duration_ms, elevated, status, decision, error_code, working_dir, cache_hit FROM entries`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	return q, args
}

// Search performs a safe FTS5 full-text search across tool calls, arguments, and outputs.
func (s *Store) Search(rawQuery string, limit int) ([]EntrySummary, error) {
	if s == nil {
		return []EntrySummary{}, nil
	}
	s.Flush()
	ftsExpr := SanitizeFTS(rawQuery)
	if ftsExpr == "" {
		return s.Recent("", "", "", limit)
	}
	limit = clampLimit(limit)
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil || s.stmtSearchFTS == nil {
		return []EntrySummary{}, nil
	}
	rows, err := s.stmtSearchFTS.Query(ftsExpr, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEntrySummaries(rows, limit)
}

// ReadEntry returns the complete stored record for a specific entry ID.
func (s *Store) ReadEntry(id int64) (EntryRecord, error) {
	if s == nil {
		return EntryRecord{}, errors.New("history store is disabled")
	}
	s.Flush()
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	if s.closed || s.readDB == nil || s.stmtReadEntry == nil {
		return EntryRecord{}, errors.New("history store is closed")
	}
	var r EntryRecord
	var isErr, elev, cacheHit int
	err := s.stmtReadEntry.QueryRow(id).Scan(
		&r.ID, &r.SessionID, &r.TimestampUTC, &r.ToolName, &r.Target, &r.ArgumentsJSON, &r.OutputText,
		&isErr, &r.DurationMs, &elev, &r.Status, &r.Decision, &r.ErrorCode, &r.WorkingDir, &cacheHit,
	)
	if err != nil {
		return EntryRecord{}, err
	}
	r.IsError = isErr != 0
	r.Elevated = elev != 0
	r.CacheHit = cacheHit != 0
	return r, nil
}

// Stats returns O(1) lock-free aggregate history metrics without blocking on SQLite commits or queries.
func (s *Store) Stats() Stats {
	if s == nil {
		return Stats{Enabled: false}
	}
	nowNs := time.Now().UnixNano()
	if nowNs-s.dbStatAtNs.Load() > int64(2*time.Second) && s.statRefreshing.CompareAndSwap(false, true) {
		if info, err := os.Stat(s.dbPath); err == nil {
			s.dbBytes.Store(info.Size())
			s.dbStatAtNs.Store(nowNs)
		}
		s.statRefreshing.Store(false)
	}
	return Stats{
		Enabled:          true,
		DBPath:           s.dbPath,
		TotalSessions:    s.totalSessions.Load(),
		TotalEntries:     s.totalEntries.Load(),
		ErrorEntries:     s.errorEntries.Load(),
		ElevatedCount:    s.elevatedCount.Load(),
		WriteErrors:      s.writeErrors.Load(),
		TerminalSessions: s.termSessions.Load(),
		TerminalChunks:   s.termChunks.Load(),
		InboxMessages:    s.inboxMessages.Load(),
		DBBytes:          s.dbBytes.Load(),
	}
}

// SanitizeFTS converts arbitrary user input into a safe quoted FTS5 token query
// so special syntax characters cannot trigger SQLite FTS5 parser errors.
func SanitizeFTS(raw string) string {
	fields := strings.Fields(raw)
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := stripFTSUnsafe(f)
		if clean == "" {
			continue
		}
		tokens = append(tokens, `"`+clean+`"`)
		if len(tokens) >= 16 {
			break
		}
	}
	return strings.Join(tokens, " AND ")
}

func stripFTSUnsafe(tok string) string {
	var sb strings.Builder
	for _, r := range tok {
		if r == '"' || r == '\'' || r == 0 || r == '*' || r == '(' || r == ')' || r == ':' {
			continue
		}
		sb.WriteRune(r)
	}
	return strings.TrimSpace(sb.String())
}

func scanEntrySummaries(rows *sql.Rows, limit int) ([]EntrySummary, error) {
	out := make([]EntrySummary, 0, min(max(limit, 8), 64))
	var flags [3]int
	for rows.Next() {
		out = append(out, EntrySummary{})
		r := &out[len(out)-1]
		if err := rows.Scan(
			&r.ID, &r.SessionID, &r.TimestampUTC, &r.ToolName, &r.Target, &r.ArgumentsJSON, &r.Snippet,
			&flags[0], &r.DurationMs, &flags[1], &r.Status, &r.Decision, &r.ErrorCode, &r.WorkingDir, &flags[2],
		); err != nil {
			return nil, err
		}
		r.IsError = flags[0] != 0
		r.Elevated = flags[1] != 0
		r.CacheHit = flags[2] != 0
	}
	return out, rows.Err()
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultQueryLimit
	}
	return min(limit, maxQueryLimit)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
