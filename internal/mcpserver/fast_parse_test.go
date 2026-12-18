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

func FuzzCallInfoRoundTrip(f *testing.F) {
	f.Add("line\nwith \"quotes\"", "🎯", "Codex", "test \\ backslash")
	f.Add("", "model", "claude.ai", "a\x00b")
	f.Fuzz(func(t *testing.T, task, model, from, desc string) {
		info := telemetry.CallInfo{TaskID: task, ModelID: model, From: from, Descrip: desc}
		encoded := appendCallInfo([]byte(`{"id":1`), info)
		var result struct {
			Info telemetry.CallInfo `json:"_meta"`
		}
		if err := json.Unmarshal(append(encoded, '}'), &result); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		var ref telemetry.CallInfo
		if err := json.Unmarshal(raw, &ref); err != nil || result.Info != ref {
			t.Fatalf("bad result %q vs %q", result.Info, ref)
		}
		var in readInput
		if parseReadInputFast(raw, &in) && in.CallInfo != ref {
			t.Fatal("fast parser mismatch")
		}
	})
}

func TestFastMetadataParity(t *testing.T) {
	raw := []byte(`{"model_id":"example","task_id":"run","from":"chatgpt.com","descrip":"inspect \"example\""}`)
	var read readInput
	var write writeInput
	var search searchInput
	var manage manageInput
	var want telemetry.CallInfo
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !parseReadInputFast(raw, &read) || !parseWriteInputFast(raw, &write) || !parseSearchInputFast(raw, &search) || !parseManageInputFast(raw, &manage) {
		t.Fatal("unexpected fallback")
	}
	for _, info := range []telemetry.CallInfo{read.CallInfo, write.CallInfo, search.CallInfo, manage.CallInfo} {
		if info != want {
			t.Fatal(info)
		}
	}
}
