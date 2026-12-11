package history

import (
	"fmt"
	"testing"

	"cleanrelay/internal/config"
	"cleanrelay/internal/security"
)

func BenchmarkHistoryRecordAndSearch(b *testing.B) {
	red := security.NewRedactor("secret-token-abcdef123456", "cf-tunnel-secret-987654")
	st, err := Open(b.TempDir(), config.HistoryConfig{
		Enabled:             true,
		MaxEntries:          50000,
		RetentionDays:       90,
		MaxOutputStoreBytes: 65536,
		RedactSecrets:       true,
	}, red.Scrub)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })

	for i := range 200 {
		_, _ = st.RecordCall(EntryRecord{
			SessionID:     "bench-sess",
			ToolName:      "exec",
			Target:        "openwrt",
			ArgumentsJSON: fmt.Sprintf(`{"cmd":"uci show network %d"}`, i),
			OutputText:    fmt.Sprintf("network.wan.proto=pppoe line=%d token=secret-token-abcdef123456", i),
			DurationMs:    12,
		})
	}

	b.Run("RecordCall", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := st.RecordCall(EntryRecord{
				SessionID:     "bench-sess",
				ToolName:      "read",
				Target:        "local",
				ArgumentsJSON: `{"path":"main.go"}`,
				OutputText:    "package main\nfunc main() {}\n",
				DurationMs:    2,
			}); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("SearchFTS", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := st.Search("pppoe network", 25); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Recent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := st.Recent("bench-sess", "exec", "openwrt", 25); err != nil {
				b.Fatal(err)
			}
		}
	})
}
