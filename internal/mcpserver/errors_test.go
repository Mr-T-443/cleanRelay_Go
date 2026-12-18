package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompactWriteAckAndExplicitDiff(t *testing.T) {
	srv, _ := newTestMCPServer(t)

	wr := rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write","arguments":{"path":"notes.txt","content":"alpha\nbeta\ngamma\n"}}}`)
	wrTxt := wr["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(wrTxt, `"ok":true`) || !strings.Contains(wrTxt, `"added":3`) || strings.Contains(wrTxt, "@@") {
		t.Fatalf("expected compact write ACK without diff, got %q", wrTxt)
	}

	rep := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write","arguments":{"path":"notes.txt","old":"beta","new":"BETA","diff":true}}}`)
	repTxt := rep["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(repTxt, `"added":1,"removed":1`) || !strings.Contains(repTxt, "+BETA") {
		t.Fatalf("expected JSON ACK + diff when diff=true, got %q", repTxt)
	}
}

func TestStructuredEditMismatchError(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	_ = rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write","arguments":{"path":"notes.txt","content":"alpha\nbeta\ngamma\n"}}}`)

	badEdit := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write","arguments":{"path":"notes.txt","old":"beta-typo","new":"BETA"}}}`)
	res := badEdit["result"].(map[string]any)
	if res["isError"] != true {
		t.Fatalf("expected isError=true on edit mismatch, got %+v", res)
	}
	errTxt := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var te ToolError
	if err := json.Unmarshal([]byte(errTxt), &te); err != nil {
		t.Fatalf("expected structured JSON ToolError, got %q (%v)", errTxt, err)
	}
	if te.Code != ErrEditMismatch || !te.Retryable || te.Details["nearest_line"] != float64(2) {
		t.Fatalf("unexpected ToolError: %+v", te)
	}
}

func TestSSHErrorHints(t *testing.T) {
	for msg, retry := range map[string]bool{"ssh: handshake failed: knownhosts: key mismatch": false, "EOF": false, "dial tcp: lookup node: server misbehaving": true} {
		e := classifyMessage("exec", "node", msg)
		if e.Code != ErrSSHConnection || e.Retryable != retry || e.Hint == "" {
			t.Fatal(e)
		}
	}
}
