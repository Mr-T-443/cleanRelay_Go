package history

import (
	"strings"
	"testing"

	"cleanrelay/internal/config"
)

func openTestTerminalStore(t *testing.T) *Store {
	t.Helper()
	scrub := func(s string) string {
		return strings.ReplaceAll(s, "SUPER_SECRET_KEY", "[REDACTED]")
	}
	store, err := Open(t.TempDir(), config.HistoryConfig{
		Enabled:       true,
		RedactSecrets: true,
	}, scrub)
	if err != nil {
		t.Fatalf("Open history: %v", err)
	}
	if store == nil {
		t.Skip("sqlite driver unavailable")
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestTerminalSessionAndTranscriptFTS(t *testing.T) {
	store := openTestTerminalStore(t)
	code := 0
	rec := TerminalSessionRecord{
		ID: "sess-1", Name: "deploy-box", Kind: "pty", Command: "bash", CWD: "/tmp/app",
		Status: "exited", ExitCode: &code, Cols: 120, Rows: 36,
		StartedAt: "2026-12-11T10:00:00Z", UpdatedAt: "2026-12-11T10:01:00Z",
	}
	if err := store.UpsertTerminalSession(rec); err != nil {
		t.Fatalf("UpsertTerminalSession: %v", err)
	}
	if err := store.AppendTerminalChunk("sess-1", "2026-12-11T10:00:30Z", "deploying service alpha token=SUPER_SECRET_KEY ok"); err != nil {
		t.Fatalf("AppendTerminalChunk: %v", err)
	}
	assertPersistedSession(t, store, "sess-1")
	assertTranscriptHitRedacted(t, store, "alpha")
	assertTranscriptReadAndReconcile(t, store)
}

func assertTranscriptReadAndReconcile(t *testing.T, store *Store) {
	t.Helper()
	sess, chunks, err := store.ReadTerminalTranscript("sess-1", 10)
	if err != nil || sess.ID != "sess-1" || len(chunks) != 1 || strings.Contains(chunks[0].Text, "SUPER_SECRET_KEY") {
		t.Fatalf("ReadTerminalTranscript = (%+v, %+v, %v)", sess, chunks, err)
	}
	running := TerminalSessionRecord{
		ID: "sess-stale", Kind: "pty", Command: "sh", Status: "running",
		Cols: 80, Rows: 24, StartedAt: "2026-12-11T10:00:00Z", UpdatedAt: "2026-12-11T10:00:00Z",
	}
	if err := store.UpsertTerminalSession(running); err != nil {
		t.Fatal(err)
	}
	n, err := store.ReconcileStaleRunningSessions()
	if err != nil || n != 1 {
		t.Fatalf("ReconcileStaleRunningSessions = (%d, %v), want (1, nil)", n, err)
	}
	gotStale, ok, _ := store.GetTerminalSession("sess-stale")
	if !ok || gotStale.Status != "interrupted" {
		t.Fatalf("expected interrupted status, got %+v", gotStale)
	}
}

func assertPersistedSession(t *testing.T, store *Store, id string) {
	t.Helper()
	got, ok, err := store.GetTerminalSession(id)
	if err != nil || !ok || got.Name != "deploy-box" {
		t.Fatalf("GetTerminalSession = (%+v, %v, %v)", got, ok, err)
	}
	if got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("unexpected ExitCode: %+v", got.ExitCode)
	}
	list, err := store.ListTerminalSessions(10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListTerminalSessions = (%+v, %v)", list, err)
	}
}

func assertTranscriptHitRedacted(t *testing.T, store *Store, query string) {
	t.Helper()
	hits, err := store.SearchTerminalHistory(query, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchTerminalHistory = (%+v, %v)", hits, err)
	}
	if strings.Contains(hits[0].Snippet, "SUPER_SECRET_KEY") {
		t.Fatalf("secret leaked in snippet: %q", hits[0].Snippet)
	}
	if !strings.Contains(hits[0].Snippet, "[REDACTED]") {
		t.Fatalf("expected redaction marker in snippet: %q", hits[0].Snippet)
	}
}
