package mcpserver

import (
	"bytes"
	"encoding/json"
	"testing"

	"cleanrelay/internal/cache"
	"cleanrelay/internal/config"
	"cleanrelay/internal/history"
	"cleanrelay/internal/telemetry"
)

func TestFastParsersParity(t *testing.T) {
	assertFastReadParse(t)
	assertFastWriteParse(t)
	assertFastSearchAndManageParse(t)
}

func assertFastReadParse(t *testing.T) {
	t.Helper()
	raw := []byte(`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"read","arguments":{"paths":["a.go","b.go"],"start":1,"end":10,"numbered":false,"refresh":true}}}`)
	env, ok := parseFastEnvelopeNoReflect(raw)
	if !ok || env.Params.Name != "read" || string(env.ID) != "42" {
		t.Fatalf("envelope parse failed: ok=%v env=%+v", ok, env)
	}
	var ri readInput
	if !parseReadInputFast(env.Params.Arguments, &ri) || len(ri.Paths) != 2 || ri.Numbered == nil || *ri.Numbered || !ri.Refresh {
		t.Fatalf("readInput fast parse mismatch: %+v", ri)
	}
}

func assertFastWriteParse(t *testing.T) {
	t.Helper()
	var wi writeInput
	wArgs := []byte(`{"path":"x.txt","content":"line1\nline2","diff":true}`)
	if !parseWriteInputFast(wArgs, &wi) || wi.Path != "x.txt" || wi.Content == nil || *wi.Content != "line1\nline2" || !wi.Diff {
		t.Fatalf("writeInput fast parse mismatch: %+v", wi)
	}
}

func assertFastSearchAndManageParse(t *testing.T) {
	t.Helper()
	var si searchInput
	sArgs := []byte(`{"query":"hello","glob":"*.go","case_sensitive":true,"max_results":50}`)
	if !parseSearchInputFast(sArgs, &si) || si.Query != "hello" || !si.CaseSensitive || si.MaxResults != 50 {
		t.Fatalf("searchInput fast parse mismatch: %+v", si)
	}
	var mi manageInput
	mArgs := []byte(`{"op":"status","args":["--short"]}`)
	if !parseManageInputFast(mArgs, &mi) || mi.Op != "status" || len(mi.Args) != 1 {
		t.Fatalf("manageInput fast parse mismatch: %+v", mi)
	}
}

func TestManageStatusJSONParity(t *testing.T) {
	payload := manageStatusResponse{
		Service: ServerName, Version: ServerVersion, Mode: config.ModeYOLO,
		ProjectRoot: "/tmp/proj", FolderJail: true, AllowSudo: false,
		ActiveSessions: 2, Terminals: 1, SSHProfiles: 3,
		Cache: cache.Metrics{
			FilesCached: 4, WatchRoot: "/tmp/proj", HotFiles: []cache.HotFile{{Path: "a.go", Hits: 9, Bytes: 120}},
			Targets: []cache.TargetCacheMetrics{{
				Target: "local", Mode: "fsnotify", Enabled: true, Files: 4,
				Roots: []cache.RootStatus{{Path: "/tmp/proj", Enabled: true, Watch: true, Status: "watching", ExcludeGlobs: []string{"*.tmp"}, MaxDepth: 3}},
			}},
		},
		Stats:   telemetry.StatsSnapshot{TotalCalls: 10, ErrorRatePct: 1.5, TotalCostUSD: 0.025},
		History: &history.Stats{Enabled: true, StorageFormat: "jsonl", DBPath: "/tmp/h", TotalEntries: 99},
	}
	want, err := json.Marshal(&payload)
	if err != nil {
		t.Fatal(err)
	}
	got := appendManageStatusJSON(nil, &payload)
	if !bytes.Equal(got, want) {
		t.Fatalf("appendManageStatusJSON mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}
