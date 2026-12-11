package history

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cleanrelay/internal/config"
	"cleanrelay/internal/security"

	"pgregory.net/rapid"
)

func openTestHistory(t *testing.T, secret string) *Store {
	t.Helper()
	var scrub func(string) string
	if secret != "" {
		scrub = security.NewRedactor(secret).Scrub
	}
	cfg := config.HistoryConfig{
		Enabled:             true,
		MaxEntries:          1000,
		RetentionDays:       30,
		MaxOutputStoreBytes: 64 * 1024,
		RedactSecrets:       true,
	}
	st, err := Open(t.TempDir(), cfg, scrub)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestHistoryRecordAndRedaction(t *testing.T) {
	st := openTestHistory(t, "super-secret-token-xyz")
	if err := st.UpsertSession(SessionRecord{
		SessionID: "sess-1", ClientName: "gemini", ClientVersion: "1.0", Hostname: "minipc", InitialCWD: "/work",
	}); err != nil {
		t.Fatal(err)
	}
	id, err := st.RecordCall(EntryRecord{
		SessionID:     "sess-1",
		ToolName:      "exec",
		Target:        "openwrt",
		ArgumentsJSON: `{"cmd":"uci show network","token":"super-secret-token-xyz"}`,
		OutputText:    "network.wan.proto=pppoe token=super-secret-token-xyz",
		DurationMs:    42,
		Elevated:      true,
	})
	if err != nil || id <= 0 {
		t.Fatalf("RecordCall failed: id=%d err=%v", id, err)
	}
	rec, err := st.ReadEntry(id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.OutputText, "super-secret-token-xyz") || strings.Contains(rec.ArgumentsJSON, "super-secret-token-xyz") {
		t.Fatalf("secret leaked into SQLite history: %+v", rec)
	}
	if !rec.Elevated || rec.Target != "openwrt" {
		t.Fatalf("unexpected entry fields: %+v", rec)
	}
	assertSearchAndStats(t, st, id)
}

func assertSearchAndStats(t *testing.T, st *Store, wantID int64) {
	t.Helper()
	hits, err := st.Search("pppoe", 10)
	if err != nil || len(hits) != 1 || hits[0].ID != wantID {
		t.Fatalf("FTS5 search failed: hits=%+v err=%v", hits, err)
	}
	if _, err := st.Search(`"unclosed (AND OR NOT: * ^ )`, 10); err != nil {
		t.Fatalf("hostile FTS5 query errored: %v", err)
	}
	assertHistoryStats(t, st)
}

func assertHistoryStats(t *testing.T, st *Store) {
	t.Helper()
	sessions, err := st.Sessions(10)
	if err != nil || len(sessions) != 1 || sessions[0].CallCount != 1 {
		t.Fatalf("Sessions mismatch: %+v err=%v", sessions, err)
	}
	stats := st.Stats()
	if !stats.Enabled || stats.TotalEntries != 1 || stats.ElevatedCount != 1 {
		t.Fatalf("Stats mismatch: %+v", stats)
	}
}

func TestSanitizeFTSProperty(t *testing.T) {
	st := openTestHistory(t, "")
	_, _ = st.RecordCall(EntryRecord{SessionID: "s", ToolName: "read", OutputText: "alpha beta gamma"})
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		if _, err := st.Search(q, 5); err != nil {
			rt.Fatalf("Search(%q) failed: %v", q, err)
		}
	})
}

func createLegacySessionsDB(t *testing.T, dir string) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
		CREATE TABLE sessions (
			session_id TEXT PRIMARY KEY,
			client_name TEXT NOT NULL,
			client_version TEXT NOT NULL,
			hostname TEXT NOT NULL,
			initial_cwd TEXT NOT NULL,
			started_at_utc TEXT NOT NULL,
			last_seen_at_utc TEXT NOT NULL,
			call_count INTEGER NOT NULL DEFAULT 0
		);
		INSERT INTO sessions VALUES ('old-1', 'claude', '1.0', 'host', '/tmp', '2026-01-01T00:00:00Z', '2026-01-01T00:05:00Z', 3);
	`)
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenMigratesLegacySessionsSchema(t *testing.T) {
	dir := t.TempDir()
	createLegacySessionsDB(t, dir)

	st, err := Open(dir, config.HistoryConfig{Enabled: true, MaxEntries: 100, RetentionDays: 30}, nil)
	if err != nil {
		t.Fatalf("Open on legacy schema failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	sessions, err := st.Sessions(10)
	if err != nil || len(sessions) != 1 || sessions[0].SessionID != "old-1" || sessions[0].CreatedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("unexpected migrated sessions: %+v err=%v", sessions, err)
	}

	st.RecordCallAsync(EntryRecord{
		SessionID:     "new-sess",
		ToolName:      "read",
		Target:        "local",
		ArgumentsJSON: `{"path":"README.md"}`,
		OutputText:    "ok",
	})
	st.Flush()
	recent, err := st.Recent("new-sess", "", "", 5)
	if err != nil || len(recent) != 1 || recent[0].ToolName != "read" {
		t.Fatalf("async record on legacy schema failed: recent=%+v err=%v", recent, err)
	}
}

func TestOpenPrepareFailureDoesNotDeadlock(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "history.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE entries (id INTEGER PRIMARY KEY);`)
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, openErr := Open(dir, config.HistoryConfig{Enabled: true}, nil)
		done <- openErr
	}()

	select {
	case openErr := <-done:
		if openErr == nil {
			t.Fatal("expected Open error for incompatible entries schema")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Open deadlocked when prepareStatements failed")
	}
}
