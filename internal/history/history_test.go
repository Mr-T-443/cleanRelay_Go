package history

import (
	"bytes"
	"os"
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

func TestHistoryRecordSearchAndRedaction(t *testing.T) {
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
		t.Fatalf("secret leaked into JSONL history: %+v", rec)
	}
	if !rec.Elevated || rec.Target != "openwrt" {
		t.Fatalf("unexpected entry fields: %+v", rec)
	}
	assertSearchAndStats(t, st, id)
}

func assertSearchAndStats(t *testing.T, st *Store, wantID int64) {
	t.Helper()
	hits, err := st.Search("pppoe network", 10)
	if err != nil || len(hits) != 1 || hits[0].ID != wantID {
		t.Fatalf("JSONL search failed: hits=%+v err=%v", hits, err)
	}
	reHits, err := st.SearchWithOptions(SearchOptions{Query: `proto=(pppoe|dhcp)`, Regex: true, Limit: 10})
	if err != nil || len(reHits) != 1 || reHits[0].ID != wantID {
		t.Fatalf("regex search failed: hits=%+v err=%v", reHits, err)
	}
	if _, err := st.Search(`"unclosed (AND OR NOT: * ^ )`, 10); err != nil {
		t.Fatalf("hostile literal query errored: %v", err)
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
	if !stats.Enabled || stats.StorageFormat != "jsonl" {
		t.Fatalf("Stats format mismatch: %+v", stats)
	}
	if stats.TotalEntries != 1 || stats.ElevatedCount != 1 {
		t.Fatalf("Stats counts mismatch: %+v", stats)
	}
	assertExportContains(t, st, "pppoe")
}

func assertExportContains(t *testing.T, st *Store, want string) {
	t.Helper()
	var buf bytes.Buffer
	n, err := st.ExportJSONL(&buf, "", "", "", false, 100)
	if err != nil || n != 1 || !strings.Contains(buf.String(), want) {
		t.Fatalf("ExportJSONL mismatch: n=%d err=%v body=%q", n, err, buf.String())
	}
}

func TestJSONLCrashTailRecoveryAndReload(t *testing.T) {
	dir := t.TempDir()
	cfg := config.HistoryConfig{Enabled: true, MaxEntries: 100, RetentionDays: 30}
	segPath := writeTwoCallsAndClose(t, dir, cfg)
	appendTornTail(t, segPath)

	st2, err := Open(dir, cfg, nil)
	if err != nil {
		t.Fatalf("reopen after crash failed: %v", err)
	}
	defer func() { _ = st2.Close() }()

	if st2.Stats().TotalEntries != 2 {
		t.Fatalf("expected 2 recovered entries, got %d", st2.Stats().TotalEntries)
	}
	id3, err := st2.RecordCall(EntryRecord{SessionID: "s1", ToolName: "exec", Target: "local", OutputText: "gamma-3"})
	if err != nil || id3 != 3 {
		t.Fatalf("expected next id=3 after reload, got id=%d err=%v", id3, err)
	}
	rec3, err := st2.ReadEntry(3)
	if err != nil || rec3.OutputText != "gamma-3" {
		t.Fatalf("ReadEntry(3) failed: %+v err=%v", rec3, err)
	}
}

func writeTwoCallsAndClose(t *testing.T, dir string, cfg config.HistoryConfig) string {
	t.Helper()
	st, err := Open(dir, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	st.RecordCallAsync(EntryRecord{SessionID: "s1", ToolName: "read", Target: "local", OutputText: "alpha-1"})
	st.RecordCallAsync(EntryRecord{SessionID: "s1", ToolName: "write", Target: "local", OutputText: "beta-2"})
	st.Flush()
	segs := st.SegmentPaths()
	if len(segs) != 1 {
		t.Fatalf("expected 1 segment, got %v", segs)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return segs[0]
}

func appendTornTail(t *testing.T, segPath string) {
	t.Helper()
	f, err := os.OpenFile(segPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"id":999,"session_id":"s1","tool_name":"exec","output_text":"torn`)
	_ = f.Close()
}

func TestRetentionPruningDropsOldSegments(t *testing.T) {
	dir := t.TempDir()
	histDir := filepath.Join(dir, "history")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldDay := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02")
	oldPath := filepath.Join(histDir, "calls-"+oldDay+".jsonl")
	if err := os.WriteFile(oldPath, []byte(`{"id":1,"session_id":"old","timestamp_utc":"`+oldDay+`T00:00:00Z","tool_name":"read","target":"local","output_text":"ancient"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir, config.HistoryConfig{Enabled: true, RetentionDays: 30, MaxEntries: 1000}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired segment %s to be pruned", oldPath)
	}
	if st.Stats().TotalEntries != 0 {
		t.Fatalf("expected 0 entries after pruning, got %d", st.Stats().TotalEntries)
	}
}

func TestSearchProperty(t *testing.T) {
	st := openTestHistory(t, "")
	_, _ = st.RecordCall(EntryRecord{SessionID: "s", ToolName: "read", OutputText: "alpha beta gamma"})
	rapid.Check(t, func(rt *rapid.T) {
		q := rapid.String().Draw(rt, "q")
		if _, err := st.Search(q, 5); err != nil {
			rt.Fatalf("Search(%q) failed: %v", q, err)
		}
	})
}
