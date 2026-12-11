package history

import (
	"bytes"
	"strings"
	"testing"

	"cleanrelay/internal/config"
)

func TestSearchFilteredAndExportJSONL(t *testing.T) {
	st, err := Open(t.TempDir(), config.HistoryConfig{Enabled: true, MaxEntries: 100}, nil)
	if err != nil || st == nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	_, _ = st.RecordCall(EntryRecord{SessionID: "s1", ToolName: "exec", Target: "openwrt", OutputText: "alpha kernel ok", IsError: false})
	_, _ = st.RecordCall(EntryRecord{SessionID: "s2", ToolName: "exec", Target: "local", OutputText: "alpha kernel fail", IsError: true})

	hits, err := st.SearchFiltered("alpha", "", "exec", "local", true, 10)
	if err != nil || len(hits) != 1 || hits[0].Target != "local" || !hits[0].IsError {
		t.Fatalf("SearchFiltered unexpected: %+v err=%v", hits, err)
	}

	var buf bytes.Buffer
	n, err := st.ExportJSONL(&buf, "", "exec", "openwrt", false, 50)
	if err != nil || n != 1 || !strings.Contains(buf.String(), "openwrt") {
		t.Fatalf("ExportJSONL unexpected: n=%d err=%v body=%s", n, err, buf.String())
	}
}

func TestInboxPersistenceStore(t *testing.T) {
	st, err := Open(t.TempDir(), config.HistoryConfig{Enabled: true, MaxEntries: 100}, nil)
	if err != nil || st == nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	rec := InboxRecord{ID: "msg-7", Text: "stay focused", Category: "instruction", Priority: "high", Status: "pending", TargetSession: "s1", CreatedAt: "12:00:00"}
	if err := st.UpsertInboxMessage(rec); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.LoadInboxMessages(10)
	if err != nil || len(loaded) != 1 || loaded[0].ID != "msg-7" || loaded[0].TargetSession != "s1" {
		t.Fatalf("LoadInboxMessages unexpected: %+v err=%v", loaded, err)
	}
}
