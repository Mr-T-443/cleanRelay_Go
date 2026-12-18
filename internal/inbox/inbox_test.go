package inbox

import (
	"strings"
	"testing"

	"cleanrelay/internal/security"
)

func TestInboxLifecyclePendingDeliveredAcknowledged(t *testing.T) {
	notifies := 0
	red := security.NewRedactor("secret-12345")
	q := New(func() { notifies++ }, red.Scrub)

	m1 := mustEnqueue(t, q, "keep default port 9494 (tok=secret-12345)", "correction", "normal")
	if m1.Status != StatusPending || strings.Contains(m1.Text, "secret-12345") {
		t.Fatalf("unexpected m1: %+v", m1)
	}
	m2 := mustEnqueue(t, q, "priority fix first", "instruction", "high")

	del := q.DeliverNext("sess-a", "read")
	if len(del) != 2 || del[0].ID != m2.ID || del[1].ID != m1.ID {
		t.Fatalf("expected high-priority first delivery, got %+v", del)
	}
	assertMCPBannerAndAck(t, q, del, &notifies)
}

func mustEnqueue(t *testing.T, q *Queue, text, cat, prio string) Message {
	t.Helper()
	m, err := q.Enqueue(text, cat, prio)
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	return m
}

func assertMCPBannerAndAck(t *testing.T, q *Queue, del []Message, notifies *int) {
	t.Helper()
	banner := FormatForMCP(del)
	if !strings.Contains(banner, "NEW USER INSTRUCTIONS") || !strings.Contains(banner, "HIGH") {
		t.Fatalf("unexpected MCP banner: %s", banner)
	}
	if c := q.Snapshot().Counts; c.Pending != 0 || c.Delivered != 2 {
		t.Fatalf("unexpected counts after delivery: %+v", c)
	}
	if len(q.DeliverNext("sess-a", "write")) != 0 {
		t.Fatal("expected 0 new deliveries on second call")
	}
	if c := q.Snapshot().Counts; c.Acknowledged != 2 || q.HasActive() || *notifies < 3 {
		t.Fatalf("expected all acknowledged & idle, got %+v active=%v notifies=%d", c, q.HasActive(), *notifies)
	}
}

func TestInboxExplicitAckDeleteAndClear(t *testing.T) {
	q := New(nil, nil)
	m1 := mustEnqueue(t, q, "msg one", "feedback", "normal")
	m2 := mustEnqueue(t, q, "msg two", "feature", "normal")
	if !q.Delete(m2.ID) {
		t.Fatal("expected Delete to return true")
	}
	q.DeliverNext("sess-b", "exec")
	if n := q.Acknowledge(m1.ID, "noted and applied"); n != 1 {
		t.Fatalf("expected 1 explicit ack, got %d", n)
	}
	if snap := q.Snapshot(); len(snap.Messages) != 1 || snap.Messages[0].AckNote != "noted and applied" {
		t.Fatalf("unexpected explicit ack state: %+v", snap.Messages)
	}
	if cleared := q.Clear(true); cleared != 1 || len(q.Snapshot().Messages) != 0 {
		t.Fatalf("expected 1 cleared and empty queue, cleared=%d", cleared)
	}
}

func TestInboxTargetSessionScoping(t *testing.T) {
	q := New(nil, nil)
	if _, err := q.EnqueueForSession("only for sess-2", "instruction", "high", "sess-2"); err != nil {
		t.Fatal(err)
	}
	if got := q.DeliverNext("sess-1", "read"); len(got) != 0 {
		t.Fatalf("expected sess-1 not to receive sess-2 message, got %+v", got)
	}
	got := q.DeliverNext("sess-2", "read")
	if len(got) != 1 || got[0].TargetSession != "sess-2" {
		t.Fatalf("expected sess-2 to receive targeted message, got %+v", got)
	}
}

func TestRotatingServiceDelivery(t *testing.T) {
	q := New(nil, nil)
	if _, err := q.EnqueueForSession("pause", "instruction", "high", "service:Codex"); err != nil {
		t.Fatal(err)
	}
	if len(q.DeliverForService("one", "read", "Claude")) != 0 {
		t.Fatal("cross-service delivery")
	}
	if len(q.DeliverForService("two", "read", "Codex")) != 1 {
		t.Fatal("missing guidance")
	}
	if len(q.DeliverForService("three", "read", "Codex")) != 0 {
		t.Fatal("duplicate delivery")
	}
}
