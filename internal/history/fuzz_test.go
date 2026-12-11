package history

import (
	"testing"

	"cleanrelay/internal/config"
)

func FuzzSanitizeFTS(f *testing.F) {
	f.Add("hello world")
	f.Add(`"unclosed (AND OR NOT: * ^ )`)
	f.Add("tool:exec OR target:openwrt*")
	st, err := Open(f.TempDir(), config.HistoryConfig{Enabled: true}, nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = st.Close() })
	_, _ = st.RecordCall(EntryRecord{SessionID: "s", ToolName: "exec", OutputText: "openwrt network reload"})
	f.Fuzz(func(t *testing.T, q string) {
		if _, err := st.Search(q, 5); err != nil {
			t.Fatalf("Search(%q) failed: %v", q, err)
		}
	})
}
