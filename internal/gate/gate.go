package gate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cleanrelay/internal/config"
	"cleanrelay/internal/telemetry"
)

const maxPreviewChars = 20_000

type Decision struct {
	Approved   bool   `json:"approved"`
	Reason     string `json:"reason"`
	Remember   bool   `json:"remember,omitempty"`
	RulePrefix string `json:"rule_prefix,omitempty"`
}

// SessionRule auto-approves matching mutating calls in permission mode for the current server lifetime.
type SessionRule struct {
	ID        string    `json:"id"`
	Tool      string    `json:"tool"`
	Prefix    string    `json:"prefix"`
	CreatedAt time.Time `json:"created_at"`
}

type PendingRequest struct {
	ID        string    `json:"id"`
	AuditID   string    `json:"audit_id"`
	Tool      string    `json:"tool"`
	Target    string    `json:"target"`
	Summary   string    `json:"summary"`
	Preview   string    `json:"preview,omitempty"`
	Args      string    `json:"args,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type pendingItem struct {
	req PendingRequest
	ch  chan Decision
}

type Manager struct {
	mu      sync.RWMutex
	seq     atomic.Uint64
	ruleSeq atomic.Uint64
	hub     *telemetry.Hub
	pending map[string]*pendingItem
	rules   []SessionRule
}

func NewManager(hub *telemetry.Hub) *Manager {
	return &Manager{
		hub:     hub,
		pending: make(map[string]*pendingItem),
	}
}

// AddRule adds an in-memory session-scoped approval rule (deduplicated).
func (m *Manager) AddRule(tool, prefix string) SessionRule {
	tl := strings.ToLower(strings.TrimSpace(tool))
	pre := strings.TrimSpace(prefix)
	m.mu.Lock()
	for _, r := range m.rules {
		if r.Tool == tl && r.Prefix == pre {
			m.mu.Unlock()
			return r
		}
	}
	rule := SessionRule{
		ID:        fmt.Sprintf("rule-%d", m.ruleSeq.Add(1)),
		Tool:      tl,
		Prefix:    pre,
		CreatedAt: time.Now(),
	}
	m.rules = append(m.rules, rule)
	m.mu.Unlock()
	if m.hub != nil {
		m.hub.Log(telemetry.LevelInfo, "GATE", "Added session approval rule %s (%s: %q)", rule.ID, rule.Tool, rule.Prefix)
	}
	return rule
}

// DeleteRule removes one session rule by ID.
func (m *Manager) DeleteRule(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rules {
		if r.ID == id {
			m.rules = append(m.rules[:i], m.rules[i+1:]...)
			return true
		}
	}
	return false
}

// ClearRules removes all session-scoped approval rules.
func (m *Manager) ClearRules() int {
	m.mu.Lock()
	n := len(m.rules)
	m.rules = nil
	m.mu.Unlock()
	return n
}

// ListRules returns active session approval rules.
func (m *Manager) ListRules() []SessionRule {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.rules) == 0 {
		return []SessionRule{}
	}
	return slices.Clone(m.rules)
}

// MatchesRule reports whether (tool, target) is covered by an active session approval rule.
func (m *Manager) MatchesRule(tool, target string) (SessionRule, bool) {
	tl := strings.ToLower(strings.TrimSpace(tool))
	tgt := strings.TrimSpace(target)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.rules {
		if r.Tool != tl && r.Tool != "*" {
			continue
		}
		if r.Prefix == "" || strings.HasPrefix(tgt, r.Prefix) {
			return r, true
		}
	}
	return SessionRule{}, false
}

func (m *Manager) RequestApproval(
	ctx context.Context,
	auditID, tool, target, summary, preview, argsJSON string,
	timeout time.Duration,
) (Decision, error) {
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	id := fmt.Sprintf("apr-%d", m.seq.Add(1))
	item := &pendingItem{
		req: PendingRequest{
			ID:        id,
			AuditID:   auditID,
			Tool:      tool,
			Target:    target,
			Summary:   summary,
			Preview:   telemetry.Truncate(preview, maxPreviewChars),
			Args:      telemetry.Truncate(argsJSON, 2000),
			CreatedAt: time.Now(),
		},
		ch: make(chan Decision, 1),
	}

	m.mu.Lock()
	m.pending[id] = item
	m.mu.Unlock()

	if m.hub != nil {
		m.hub.UpdateAudit(auditID, func(e *telemetry.AuditEntry) {
			e.Status = "waiting_approval"
		})
		m.hub.Broadcast(telemetry.Event{Type: "pending_added", Data: item.req})
	}

	defer func() {
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		if m.hub != nil {
			m.hub.Broadcast(telemetry.Event{Type: "pending_resolved", Data: map[string]string{"id": id}})
		}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case dec := <-item.ch:
		m.logDecision(id, item.req.Tool, dec, time.Since(item.req.CreatedAt))
		if dec.Approved && dec.Remember {
			pre := strings.TrimSpace(dec.RulePrefix)
			if pre == "" {
				pre = defaultRulePrefix(item.req.Tool, item.req.Target)
			}
			m.AddRule(item.req.Tool, pre)
		}
		return dec, nil
	case <-timer.C:
		m.logDecision(id, item.req.Tool, Decision{Approved: false, Reason: "approval timed out"}, time.Since(item.req.CreatedAt))
		return Decision{Approved: false, Reason: "approval timed out"}, context.DeadlineExceeded
	case <-ctx.Done():
		m.logDecision(id, item.req.Tool, Decision{Approved: false, Reason: "request cancelled"}, time.Since(item.req.CreatedAt))
		return Decision{Approved: false, Reason: "request cancelled"}, ctx.Err()
	}
}

func (m *Manager) logDecision(id, tool string, dec Decision, wait time.Duration) {
	if m.hub == nil {
		return
	}
	if dec.Approved {
		m.hub.Log(telemetry.LevelInfo, "GATE", "+++ approved id=%s tool=%s (%dms)", id, tool, wait.Milliseconds())
		return
	}
	m.hub.Log(telemetry.LevelWarn, "GATE", "--- denied id=%s tool=%s reason=%q (%dms)", id, tool, dec.Reason, wait.Milliseconds())
}

func (m *Manager) Decide(id string, dec Decision) error {
	m.mu.RLock()
	item, ok := m.pending[id]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown or expired approval: %s", id)
	}
	select {
	case item.ch <- dec:
		return nil
	default:
		return fmt.Errorf("approval %s already decided", id)
	}
}

func (m *Manager) ListPending() []PendingRequest {
	m.mu.RLock()
	out := make([]PendingRequest, 0, len(m.pending))
	for _, it := range m.pending {
		out = append(out, it.req)
	}
	m.mu.RUnlock()
	slices.SortFunc(out, func(a, b PendingRequest) int {
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	return out
}

// CheckMode enforces YOLO / Permission / Read-Only semantics.
func (m *Manager) CheckMode(
	ctx context.Context,
	st config.Settings,
	auditID, tool, target, summary, preview, argsJSON string,
	mutating bool,
) (string, error) {
	if !mutating {
		return "allowed", nil
	}
	switch st.Mode {
	case config.ModeYOLO:
		return "allowed", nil
	case config.ModeReadOnly:
		return "blocked_readonly", fmt.Errorf("server is in read-only mode; %q is not permitted", tool)
	case config.ModePermission:
		return m.checkPermissionMode(ctx, st, auditID, tool, target, summary, preview, argsJSON)
	default:
		return "error", fmt.Errorf("unknown mode: %s", st.Mode)
	}
}

func (m *Manager) checkPermissionMode(
	ctx context.Context,
	st config.Settings,
	auditID, tool, target, summary, preview, argsJSON string,
) (string, error) {
	if rule, ok := m.MatchesRule(tool, target); ok {
		if m.hub != nil {
			m.hub.Log(telemetry.LevelInfo, "GATE", "+++ auto-approved via session rule %s tool=%s target=%s", rule.ID, tool, target)
		}
		return "approved", nil
	}
	dec, err := m.RequestApproval(ctx, auditID, tool, target, summary, preview, argsJSON, time.Duration(st.ApprovalTimeoutSec)*time.Second)
	if err != nil {
		if err == context.DeadlineExceeded {
			return "timeout", err
		}
		return "cancelled", err
	}
	if !dec.Approved {
		reason := dec.Reason
		if reason == "" {
			reason = "denied by user in WebUI"
		}
		return "denied", fmt.Errorf("permission denied: %s", reason)
	}
	return "approved", nil
}

func defaultRulePrefix(tool, target string) string {
	t := strings.TrimSpace(target)
	if t == "" {
		return ""
	}
	if strings.EqualFold(tool, "exec") {
		if fields := strings.Fields(t); len(fields) > 0 {
			return fields[0]
		}
	}
	return t
}
