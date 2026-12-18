// Package inbox implements a non-interrupting live user guidance queue.
// Users submit instructions, feedback, feature requests, or corrections from the WebUI
// while the AI is actively working; queued messages are injected into the next MCP
// response and transition through pending -> delivered -> acknowledged.
package inbox

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	StatusPending      = "pending"
	StatusDelivered    = "delivered"
	StatusAcknowledged = "acknowledged"

	maxMessages     = 200
	maxMessageChars = 8192
)

// Message represents a single queued user guidance item.
type Message struct {
	ID             string `json:"id"`
	Text           string `json:"text"`
	Category       string `json:"category"` // instruction | correction | feature | feedback
	Priority       string `json:"priority"` // normal | high
	Status         string `json:"status"`   // pending | delivered | acknowledged
	TargetSession  string `json:"target_session,omitempty"`
	CreatedAt      string `json:"created_at"`
	DeliveredAt    string `json:"delivered_at,omitempty"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	DeliveredTool  string `json:"delivered_tool,omitempty"`
	AckNote        string `json:"ack_note,omitempty"`
}

// PersistenceStore optionally persists live guidance messages across restarts.
type PersistenceStore interface {
	SaveMessage(m Message)
	DeleteMessage(id string)
	ClearMessages(onlyAcknowledged bool)
	LoadMessages(limit int) []Message
}

// Counts summarizes message totals by lifecycle status.
type Counts struct {
	Pending      int `json:"pending"`
	Delivered    int `json:"delivered"`
	Acknowledged int `json:"acknowledged"`
	Total        int `json:"total"`
}

// Snapshot is returned by /api/inbox and /api/state.
type Snapshot struct {
	Messages []Message `json:"messages"`
	Counts   Counts    `json:"counts"`
}

// Queue manages live user steering messages with zero-lock fast path when idle.
type Queue struct {
	mu       sync.RWMutex
	seq      atomic.Uint64
	version  atomic.Uint64
	active   atomic.Int64 // pending + delivered count for lock-free hot-path check
	msgs     []Message
	onChange func()
	scrubFn  func(string) string
	store    PersistenceStore
}

// AttachPersistence binds an optional persistent store and hydrates any saved messages.
func (q *Queue) AttachPersistence(ps PersistenceStore) {
	if q == nil || ps == nil {
		return
	}
	loaded := ps.LoadMessages(maxMessages)
	q.mu.Lock()
	q.store = ps
	if len(loaded) > 0 {
		q.msgs = loaded
		q.syncSeqFromLoadedLocked(loaded)
		q.recountActiveLocked()
	}
	q.mu.Unlock()
	if len(loaded) > 0 {
		q.version.Add(1)
	}
}

func (q *Queue) syncSeqFromLoadedLocked(loaded []Message) {
	var maxID uint64
	for _, m := range loaded {
		if strings.HasPrefix(m.ID, "msg-") {
			if n, err := strconv.ParseUint(strings.TrimPrefix(m.ID, "msg-"), 10, 64); err == nil && n > maxID {
				maxID = n
			}
		}
	}
	if maxID > q.seq.Load() {
		q.seq.Store(maxID)
	}
}

// New constructs an empty live guidance Queue.
func New(onChange func(), scrubFn func(string) string) *Queue {
	return &Queue{
		msgs:     make([]Message, 0, 16),
		onChange: onChange,
		scrubFn:  scrubFn,
	}
}

// SetRedactor updates the secret scrubbing function.
func (q *Queue) SetRedactor(fn func(string) string) {
	q.mu.Lock()
	q.scrubFn = fn
	q.mu.Unlock()
}

// Version returns a monotonic counter bumped on every queue state change.
func (q *Queue) Version() uint64 {
	if q == nil {
		return 0
	}
	return q.version.Load()
}

// HasActive reports whether any pending or delivered messages require MCP lifecycle processing.
func (q *Queue) HasActive() bool {
	return q != nil && q.active.Load() > 0
}

// Enqueue adds a new pending user guidance message (targeted to any session).
func (q *Queue) Enqueue(text, category, priority string) (Message, error) {
	return q.EnqueueForSession(text, category, priority, "")
}

// EnqueueForSession adds a pending user guidance message optionally scoped to one session ID.
func (q *Queue) EnqueueForSession(text, category, priority, targetSession string) (Message, error) {
	clean := strings.TrimSpace(text)
	if clean == "" {
		return Message{}, errors.New("message text cannot be empty")
	}
	if len(clean) > maxMessageChars {
		clean = clean[:maxMessageChars]
	}
	cat := normalizeCategory(category)
	prio := normalizePriority(priority)
	tgt := normalizeTargetSession(targetSession)

	q.mu.Lock()
	if q.scrubFn != nil {
		clean = q.scrubFn(clean)
	}
	id := "msg-" + strconv.FormatUint(q.seq.Add(1), 10)
	msg := Message{
		ID:            id,
		Text:          clean,
		Category:      cat,
		Priority:      prio,
		Status:        StatusPending,
		TargetSession: tgt,
		CreatedAt:     time.Now().Format("15:04:05"),
	}
	q.msgs = append(q.msgs, msg)
	q.trimLocked()
	q.recountActiveLocked()
	ps := q.store
	q.mu.Unlock()

	if ps != nil {
		ps.SaveMessage(msg)
	}
	q.notify()
	return msg, nil
}

func normalizeTargetSession(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.EqualFold(s, "any") || strings.EqualFold(s, "all") {
		return ""
	}
	return s
}

// DeliverNext acknowledges previously delivered messages for sessionID (since the AI
// has now continued to a subsequent tool call) and marks matching pending messages as delivered.
func (q *Queue) DeliverNext(sessionID, toolName string) []Message {
	return q.DeliverForService(sessionID, toolName, "")
}

func (q *Queue) DeliverForService(sessionID, toolName, service string) []Message {
	if !q.HasActive() {
		return nil
	}
	now := time.Now().Format("15:04:05")
	q.mu.Lock()
	mutated := q.ackDeliveredLocked(sessionID, now)
	delivered := q.collectPendingLocked(sessionID, toolName, service, now)
	mutated = append(mutated, delivered...)
	if len(mutated) > 0 {
		q.recountActiveLocked()
	}
	ps := q.store
	q.mu.Unlock()

	persistMessages(ps, mutated)
	if len(mutated) > 0 {
		q.notify()
	}
	return delivered
}

func (q *Queue) ackDeliveredLocked(sessionID, now string) []Message {
	var acked []Message
	for i := range q.msgs {
		m := &q.msgs[i]
		if m.Status != StatusDelivered || (m.SessionID != "" && m.SessionID != sessionID) {
			continue
		}
		m.Status = StatusAcknowledged
		m.AcknowledgedAt = now
		if m.AckNote == "" {
			m.AckNote = "acknowledged on subsequent tool call"
		}
		acked = append(acked, *m)
	}
	return acked
}

func persistMessages(ps PersistenceStore, msgs []Message) {
	if ps == nil {
		return
	}
	for _, m := range msgs {
		ps.SaveMessage(m)
	}
}

func (q *Queue) collectPendingLocked(sessionID, toolName, service, now string) []Message {
	var high, normal []Message
	for i := range q.msgs {
		m := &q.msgs[i]
		if m.Status != StatusPending {
			continue
		}
		if !matchesRecipient(m.TargetSession, sessionID, service) {
			continue
		}
		m.Status = StatusDelivered
		m.DeliveredAt = now
		m.SessionID = sessionID
		m.DeliveredTool = toolName
		if m.Priority == "high" {
			high = append(high, *m)
		} else {
			normal = append(normal, *m)
		}
	}
	if len(high) == 0 && len(normal) == 0 {
		return nil
	}
	return append(high, normal...)
}

// Acknowledge explicitly marks one message ID (or "all"/empty for all active) as acknowledged.
func (q *Queue) Acknowledge(idOrAll, note string) int {
	if q == nil {
		return 0
	}
	target := strings.TrimSpace(idOrAll)
	ackAll := target == "" || strings.EqualFold(target, "all")
	cleanNote := strings.TrimSpace(note)
	now := time.Now().Format("15:04:05")

	q.mu.Lock()
	if q.scrubFn != nil && cleanNote != "" {
		cleanNote = q.scrubFn(cleanNote)
	}
	acked := q.ackMatchingLocked(target, ackAll, cleanNote, now)
	if len(acked) > 0 {
		q.recountActiveLocked()
	}
	ps := q.store
	q.mu.Unlock()

	if ps != nil {
		for _, m := range acked {
			ps.SaveMessage(m)
		}
	}
	if len(acked) > 0 {
		q.notify()
	}
	return len(acked)
}

func (q *Queue) ackMatchingLocked(target string, ackAll bool, cleanNote, now string) []Message {
	var acked []Message
	for i := range q.msgs {
		m := &q.msgs[i]
		if m.Status == StatusAcknowledged {
			continue
		}
		if !ackAll && !strings.EqualFold(m.ID, target) {
			continue
		}
		if m.DeliveredAt == "" {
			m.DeliveredAt = now
		}
		m.Status = StatusAcknowledged
		m.AcknowledgedAt = now
		if cleanNote != "" {
			m.AckNote = cleanNote
		}
		acked = append(acked, *m)
	}
	return acked
}

// Delete removes a message by ID.
func (q *Queue) Delete(id string) bool {
	if q == nil || strings.TrimSpace(id) == "" {
		return false
	}
	found := false
	q.mu.Lock()
	for i := range q.msgs {
		if q.msgs[i].ID == id {
			q.msgs = append(q.msgs[:i], q.msgs[i+1:]...)
			found = true
			break
		}
	}
	if found {
		q.recountActiveLocked()
	}
	ps := q.store
	q.mu.Unlock()
	if found && ps != nil {
		ps.DeleteMessage(id)
	}
	if found {
		q.notify()
	}
	return found
}

// Clear removes acknowledged messages (or all messages when onlyAcknowledged is false).
func (q *Queue) Clear(onlyAcknowledged bool) int {
	if q == nil {
		return 0
	}
	removed := 0
	q.mu.Lock()
	if !onlyAcknowledged {
		removed = len(q.msgs)
		q.msgs = q.msgs[:0]
	} else {
		kept := q.msgs[:0]
		for _, m := range q.msgs {
			if m.Status == StatusAcknowledged {
				removed++
				continue
			}
			kept = append(kept, m)
		}
		q.msgs = kept
	}
	if removed > 0 {
		q.recountActiveLocked()
	}
	ps := q.store
	q.mu.Unlock()
	if removed > 0 && ps != nil {
		ps.ClearMessages(onlyAcknowledged)
	}
	if removed > 0 {
		q.notify()
	}
	return removed
}

// Snapshot returns newest-first messages and lifecycle counts.
func (q *Queue) Snapshot() Snapshot {
	if q == nil {
		return Snapshot{Messages: []Message{}}
	}
	q.mu.RLock()
	n := len(q.msgs)
	out := make([]Message, n)
	var counts Counts
	counts.Total = n
	for i := range n {
		m := q.msgs[n-1-i]
		out[i] = m
		switch m.Status {
		case StatusPending:
			counts.Pending++
		case StatusDelivered:
			counts.Delivered++
		case StatusAcknowledged:
			counts.Acknowledged++
		}
	}
	q.mu.RUnlock()
	return Snapshot{Messages: out, Counts: counts}
}

// FormatForMCP renders delivered messages as a clearly delimited steering banner.
func FormatForMCP(msgs []Message) string {
	if len(msgs) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[NEW USER INSTRUCTIONS — Live Steering Queue (%d message(s))]\n", len(msgs))
	sb.WriteString("The user submitted live guidance while you were working. Acknowledge, retain this context, and adapt your ongoing work without restarting:\n")
	for _, m := range msgs {
		prio := ""
		if m.Priority == "high" {
			prio = " | HIGH"
		}
		fmt.Fprintf(&sb, "- [%s%s | %s | %s] %s\n", m.ID, prio, m.Category, m.CreatedAt, m.Text)
	}
	sb.WriteString("(Optional: call manage(op=\"ack\", path=\"all\", dest=\"short note\") to confirm immediately; otherwise auto-acknowledged on your next tool call.)\n")
	return sb.String()
}

func (q *Queue) trimLocked() {
	if len(q.msgs) <= maxMessages {
		return
	}
	for i := 0; i < len(q.msgs) && len(q.msgs) > maxMessages; {
		if q.msgs[i].Status == StatusAcknowledged {
			q.msgs = slices.Delete(q.msgs, i, i+1)
			continue
		}
		i++
	}
	if len(q.msgs) > maxMessages {
		q.msgs = slices.Clone(q.msgs[len(q.msgs)-maxMessages:])
	}
}

func (q *Queue) recountActiveLocked() {
	var n int64
	for _, m := range q.msgs {
		if m.Status == StatusPending || m.Status == StatusDelivered {
			n++
		}
	}
	q.active.Store(n)
}

func (q *Queue) notify() {
	q.version.Add(1)
	if q.onChange != nil {
		q.onChange()
	}
}

func normalizeCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "correction", "feature", "feedback", "instruction":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "instruction"
	}
}

func normalizePriority(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "high") {
		return "high"
	}
	return "normal"
}

func matchesRecipient(target, session, service string) bool {
	if strings.HasPrefix(target, "service:") {
		return service != "" && service != "unknown" && target == "service:"+service
	}
	return target == "" || target == session
}
