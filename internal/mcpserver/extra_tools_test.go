package mcpserver

import (
	"context"
	"strings"
	"testing"

	"cleanrelay/internal/config"
	"cleanrelay/internal/history"
	"cleanrelay/internal/inbox"
	"cleanrelay/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAlphabeticalTools(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	tools := srv.Tools()
	want := []string{"batch", "exec", "history", "manage", "read", "search", "write"}
	if len(tools) != len(want) {
		t.Fatalf("got %d tools, want %d", len(tools), len(want))
	}
	for i, w := range want {
		if tools[i].Name != w {
			t.Fatalf("tools[%d]=%q want %q", i, tools[i].Name, w)
		}
	}
}

func TestManageDevicesStatusAndHistoryTool(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	red := security.NewRedactor(srv.store.Secrets()...)
	hist, err := history.Open(srv.store.HomeDir(), srv.store.Get().History, red.Scrub)
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	srv.SetHistory(hist)
	srv.SetRedactor(red)

	if err := srv.store.UpsertSSHProfile(config.SSHProfileUpdate{
		SSHProfile: config.SSHProfile{Name: "openwrt", Host: "192.168.1.1", User: "root", DefaultCWD: "/root", Description: "Router"},
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), sessCtxKey, "test-sess")

	devRes, _, err := srv.handleManage(ctx, manageInput{Op: "devices"})
	devText := mustToolText(t, devRes, err)
	if !strings.Contains(devText, `"openwrt"`) || !strings.Contains(devText, `"local"`) {
		t.Fatalf("unexpected devices output: %s", devText)
	}
	stRes, _, err := srv.handleManage(ctx, manageInput{Op: "status"})
	stText := mustToolText(t, stRes, err)
	if !strings.Contains(stText, `"cleanrelay"`) {
		t.Fatalf("unexpected status output: %s", stText)
	}
	histRes, _, err := srv.handleHistory(ctx, historyInput{Op: "recent", Limit: 10})
	histText := mustToolText(t, histRes, err)
	if !strings.Contains(histText, `"manage"`) {
		t.Fatalf("expected manage calls in history: %s", histText)
	}
}

func TestHistoryCapturesBlockedCallsRedactsAdHocPasswordAndQueriesAllTables(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	red := security.NewRedactor(srv.store.Secrets()...)
	hist, err := history.Open(srv.store.HomeDir(), srv.store.Get().History, red.Scrub)
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	srv.SetHistory(hist)
	srv.SetRedactor(red)

	ctx := context.WithValue(context.Background(), sessCtxKey, "sec-sess")
	// 1. Read-only mode blocks mutating write -> must still be persisted with error_code
	_ = srv.store.SetMode(config.ModeReadOnly)
	blockedRes, _, _ := srv.handleWrite(ctx, writeInput{Path: "blocked.txt", Content: strPtr("nope")})
	if blockedRes == nil || !blockedRes.IsError {
		t.Fatalf("expected readonly block, got %+v", blockedRes)
	}
	// 2. Ad-hoc SSH password in execInput must be scrubbed before audit/history marshaling
	_ = srv.store.SetMode(config.ModeYOLO)
	_, _, _ = srv.handleExec(ctx, execInput{Cmd: "id", Host: "127.0.0.1", Port: 1, Password: "inline-ssh-password-999"})

	errHistRes, _, err := srv.handleHistory(ctx, historyInput{Op: "recent", ErrorsOnly: true, Limit: 10})
	errHistText := mustToolText(t, errHistRes, err)
	if !strings.Contains(errHistText, `"ERR_READONLY_MODE"`) || !strings.Contains(errHistText, `"blocked_readonly"`) {
		t.Fatalf("expected blocked_readonly entry in errors_only history, got: %s", errHistText)
	}
	if strings.Contains(errHistText, "inline-ssh-password-999") {
		t.Fatalf("ad-hoc SSH password leaked into history arguments_json: %s", errHistText)
	}

	// 3. Terminal & Inbox history ops via MCP history tool
	assertTerminalAndInboxHistoryOps(t, srv, hist, ctx)
}

func assertTerminalAndInboxHistoryOps(t *testing.T, srv *Server, hist *history.Store, ctx context.Context) {
	t.Helper()
	_ = hist.UpsertTerminalSession(history.TerminalSessionRecord{
		ID: "sess-ab12-1", Name: "build", Kind: "pty", Command: "make", Status: "exited",
		Cols: 80, Rows: 24, StartedAt: "2026-12-11T10:00:00Z", UpdatedAt: "2026-12-11T10:01:00Z",
	})
	_ = hist.AppendTerminalChunk("sess-ab12-1", "2026-12-11T10:00:10Z", "compile complete unique_marker_42\n")
	_ = hist.UpsertInboxMessage(history.InboxRecord{
		ID: "msg-1", Text: "check memory usage", Category: "instruction", Priority: "high",
		Status: "acknowledged", CreatedAt: "2026-12-11T10:00:00Z", AckNote: "verified",
	})

	termList := mustToolText(t, mustHistoryCall(t, srv, ctx, historyInput{Op: "terminals", Query: "unique_marker_42"}), nil)
	if !strings.Contains(termList, "sess-ab12-1") {
		t.Fatalf("expected terminal FTS hit, got: %s", termList)
	}
	termRead := mustToolText(t, mustHistoryCall(t, srv, ctx, historyInput{Op: "terminal_read", TerminalID: "sess-ab12-1"}), nil)
	if !strings.Contains(termRead, "unique_marker_42") {
		t.Fatalf("expected terminal transcript chunk, got: %s", termRead)
	}
	inboxList := mustToolText(t, mustHistoryCall(t, srv, ctx, historyInput{Op: "inbox", Status: "acknowledged"}), nil)
	if !strings.Contains(inboxList, "check memory usage") || !strings.Contains(inboxList, "verified") {
		t.Fatalf("expected inbox history record, got: %s", inboxList)
	}
}

func mustHistoryCall(t *testing.T, srv *Server, ctx context.Context, in historyInput) *mcp.CallToolResult {
	t.Helper()
	res, _, err := srv.handleHistory(ctx, in)
	if err != nil {
		t.Fatalf("handleHistory(%+v) err=%v", in, err)
	}
	return res
}

func strPtr(s string) *string { return &s }

func mustToolText(t *testing.T, res *mcp.CallToolResult, err error) string {
	t.Helper()
	if err != nil || res == nil || res.IsError || len(res.Content) == 0 {
		t.Fatalf("tool call failed: err=%v res=%+v", err, res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestLiveGuidanceInjectionAndAck(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	q := inbox.New(nil, nil)
	srv.SetInbox(q)
	ctx := context.WithValue(context.Background(), sessCtxKey, "steer-sess")

	msg, err := q.Enqueue("use strict error checking everywhere", "instruction", "high")
	if err != nil {
		t.Fatal(err)
	}
	// Next MCP tool response automatically injects pending guidance -> status becomes delivered
	res1, _, err := srv.handleManage(ctx, manageInput{Op: "status"})
	txt1 := mustToolText(t, res1, err)
	if !strings.Contains(txt1, "NEW USER INSTRUCTIONS") || !strings.Contains(txt1, msg.ID) {
		t.Fatalf("expected live guidance injected in MCP response, got: %s", txt1)
	}
	if snap := q.Snapshot(); snap.Counts.Delivered != 1 || snap.Counts.Pending != 0 {
		t.Fatalf("expected 1 delivered message, got %+v", snap.Counts)
	}

	// Explicit ack or next tool call transitions delivered -> acknowledged
	res2, _, err := srv.handleManage(ctx, manageInput{Op: "ack", Path: msg.ID, Dest: "applied"})
	txt2 := mustToolText(t, res2, err)
	if !strings.Contains(txt2, "Acknowledged 1") {
		t.Fatalf("unexpected ack output: %s", txt2)
	}
	if snap := q.Snapshot(); snap.Counts.Acknowledged != 1 || snap.Messages[0].AckNote != "applied" {
		t.Fatalf("expected acknowledged message with note, got %+v", snap)
	}
}
