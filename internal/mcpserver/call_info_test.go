package mcpserver

import (
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/telemetry"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCallInfoSchema(t *testing.T) {
	s, _ := newTestMCPServer(t)
	list := rpcPost(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	for _, v := range list["result"].(map[string]any)["tools"].([]any) {
		tool := v.(map[string]any)
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		for _, k := range []string{"task_id", "from", "descrip", "model_id"} {
			if props[k] == nil {
				t.Errorf("%v lacks %s", tool["name"], k)
			}
		}
	}
}

func TestCallInfo(t *testing.T) {
	s, _ := newTestMCPServer(t)
	resp := rpcPost(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"path":".","task_id":"check","from":"claude-code","descrip":"Check files."},"_meta":{"model":"test-1"}}}`)
	meta := resp["result"].(map[string]any)["_meta"].(map[string]any)
	if meta["task_id"] != "check" || meta["from"] != "Claude Code" || meta["model_id"] != "test-1" || meta["descrip"] != "Check files." {
		t.Fatal(meta)
	}
	if a := s.hub.ListAudit()[0]; a.From != "Claude Code" || a.TaskID != "check" {
		t.Fatal(a)
	}
	resp = rpcPost(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"path":"missing-file"}}}`)
	result := resp["result"].(map[string]any)
	if result["isError"] != true || result["_meta"].(map[string]any)["model_id"] != "unknown" {
		t.Fatal(result)
	}
}

func TestServiceSignals(t *testing.T) {
	for sig, want := range map[string]string{"https://chatgpt.com": "chatgpt.com", "Claude-Code/1": "Claude Code", "codex_cli_rs": "Codex", "gemini.google.com": "gemini.google.com", "curl": "unknown"} {
		if got := resolveSource("", telemetry.ClientRecord{UserAgent: sig}); got != want {
			t.Errorf("%s: %s", sig, got)
		}
	}
}

func TestGuidanceAcrossHTTPNodes(t *testing.T) {
	s, _ := newTestMCPServer(t)
	q := inbox.New(nil, nil)
	s.SetInbox(q)
	if _, err := q.EnqueueForSession("pause-work", "instruction", "normal", "service:chatgpt.com"); err != nil {
		t.Fatal(err)
	}
	call := func(ip, agent string) string {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"path":"."}}}`))
		r.RemoteAddr = ip + ":1234"
		r.Header.Set("User-Agent", agent)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		s.HandleHTTPMCP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(call("192.0.2.1", "Claude Code"), "pause-work") {
		t.Fatal("wrong recipient")
	}
	if !strings.Contains(call("192.0.2.2", "ChatGPT"), "pause-work") {
		t.Fatal("missing delivery")
	}
	if strings.Contains(call("192.0.2.3", "ChatGPT"), "pause-work") {
		t.Fatal("duplicate delivery")
	}
}
