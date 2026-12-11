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
