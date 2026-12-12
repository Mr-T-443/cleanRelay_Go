package execx

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SetSessionName assigns an optional human-friendly label to a WebUI terminal tab.
func (m *Manager) SetSessionName(id, name string) (SessionSnapshot, error) {
	se, err := m.lookup(id)
	if err != nil {
		return SessionSnapshot{}, err
	}
	se.mu.Lock()
	se.name = strings.TrimSpace(name)
	se.mu.Unlock()
	m.notify()
	return se.snapshot(), nil
}

// RespawnSession restarts an exited WebUI terminal tab using its saved target/CWD/command.
func (m *Manager) RespawnSession(ctx context.Context, id, defaultDir string) (SessionSnapshot, error) {
	se, err := m.lookup(id)
	if err != nil {
		return SessionSnapshot{}, fmt.Errorf("session %s not found", id)
	}
	snap := se.snapshot()
	dir := snap.CWD
	if dir == "" {
		dir = defaultDir
	}
	newSnap, err := m.respawnByKind(ctx, snap, dir)
	if err != nil {
		return SessionSnapshot{}, err
	}
	if snap.Name != "" {
		if named, nErr := m.SetSessionName(newSnap.ID, snap.Name); nErr == nil {
			return named, nil
		}
	}
	return newSnap, nil
}

func (m *Manager) respawnByKind(ctx context.Context, snap SessionSnapshot, dir string) (SessionSnapshot, error) {
	if snap.Kind == "ssh" || snap.Profile != "" {
		return m.StartWebSession(ctx, "ssh", snap.Profile, dir, snap.Cols, snap.Rows)
	}
	cols, rows := clampTermSize(snap.Cols, snap.Rows)
	defShell, _, _, _, _ := m.terminalDefaults()
	cmd := strings.TrimSpace(snap.Command)
	if cmd == "" {
		cmd = defaultInteractiveShell(defShell)
	}
	return m.startPTYSession(cmd, dir, cols, rows)
}

func (m *Manager) registerActiveExec(meta ActiveExec, cancel context.CancelFunc) string {
	meta.ID = m.nextExecID()
	meta.StartedAt = time.Now()
	if meta.Target == "" {
		meta.Target = "local"
	}
	m.mu.Lock()
	m.activeExecs[meta.ID] = &activeExecEntry{meta: meta, cancel: cancel}
	m.mu.Unlock()
	m.notify()
	return meta.ID
}

func (m *Manager) unregisterActiveExec(id string) {
	m.mu.Lock()
	_, existed := m.activeExecs[id]
	delete(m.activeExecs, id)
	m.mu.Unlock()
	if existed {
		m.notify()
	}
}

// ListActiveExecs returns all currently in-flight command executions ordered oldest-first.
func (m *Manager) ListActiveExecs() []ActiveExec {
	m.mu.RLock()
	out := make([]ActiveExec, 0, len(m.activeExecs))
	for _, e := range m.activeExecs {
		out = append(out, e.meta)
	}
	m.mu.RUnlock()
	slices.SortFunc(out, func(a, b ActiveExec) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

// CancelExec cancels one in-flight command execution by ID.
func (m *Manager) CancelExec(id string) error {
	m.mu.RLock()
	entry, ok := m.activeExecs[id]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown active execution: %s", id)
	}
	entry.cancel()
	return nil
}

// CancelExecs cancels all in-flight command executions matching filter and returns their IDs.
func (m *Manager) CancelExecs(filter CancelFilter) []string {
	m.mu.RLock()
	var matched []*activeExecEntry
	for _, e := range m.activeExecs {
		if matchesCancelFilter(e.meta, filter) {
			matched = append(matched, e)
		}
	}
	m.mu.RUnlock()
	ids := make([]string, 0, len(matched))
	for _, e := range matched {
		ids = append(ids, e.meta.ID)
		e.cancel()
	}
	slices.Sort(ids)
	return ids
}

func matchesCancelFilter(meta ActiveExec, f CancelFilter) bool {
	if f.ID != "" && meta.ID != f.ID {
		return false
	}
	if f.ElevatedOnly && !meta.Elevated {
		return false
	}
	if f.Target != "" && !strings.EqualFold(meta.Target, f.Target) {
		return false
	}
	return true
}

// KillElevated stops all currently running elevated executions and any elevated terminal sessions.
func (m *Manager) KillElevated() int {
	cancelled := m.CancelExecs(CancelFilter{ElevatedOnly: true})
	stoppedTerms := m.killElevatedTerminals()
	return len(cancelled) + stoppedTerms
}

func (m *Manager) killElevatedTerminals() int {
	m.mu.RLock()
	var ids []string
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.elevated && s.status == "running" {
			ids = append(ids, s.id)
		}
		s.mu.Unlock()
	}
	m.mu.RUnlock()
	for _, id := range ids {
		_ = m.Kill(id)
	}
	return len(ids)
}

func formatActiveExecListJSON(list []ActiveExec) string {
	type listResp struct {
		OK     bool         `json:"ok"`
		Count  int          `json:"count"`
		Active []ActiveExec `json:"active"`
	}
	if list == nil {
		list = []ActiveExec{}
	}
	b, _ := json.Marshal(listResp{OK: true, Count: len(list), Active: list})
	return string(b)
}
