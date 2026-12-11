package history

import (
	"strings"
	"testing"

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
