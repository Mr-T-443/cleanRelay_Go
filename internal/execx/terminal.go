package execx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/x/vt"
)

const (
	defaultScrollbackLines = 4000
	defaultTailLines       = 40
	defaultIdleMs          = 200
	maxWaitActionMs        = 30_000
	maxSearchHits          = 50
	persistFlushBytes      = 4096
)

// TerminalNotice is a compact completion event emitted to AI clients on their next MCP response.
type TerminalNotice struct {
	SessionID string `json:"id"`
	Name      string `json:"name,omitempty"`
	Kind      string `json:"kind"`
	Profile   string `json:"profile,omitempty"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exit_code"`
	Seq       uint64 `json:"seq"`
	At        string `json:"at"`
}

// TerminalPersistence persists terminal metadata and searchable transcript chunks.
type TerminalPersistence interface {
	SaveTerminalSession(s SessionSnapshot)
	SaveTerminalChunk(sessionID, tsUTC, text string)
	LoadTerminalSession(id string) (SessionSnapshot, bool)
}

// TerminalResponseHeader is the compact 1-line JSON header prepended to terminal views.
type TerminalResponseHeader struct {
	OK          bool   `json:"ok"`
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Kind        string `json:"kind"`
	Profile     string `json:"profile,omitempty"`
	Status      string `json:"status"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
	Seq         uint64 `json:"seq"`
	View        string `json:"view"`
	AltScreen   bool   `json:"alt_screen,omitempty"`
	CursorRow   int    `json:"cursor_row,omitempty"`
	CursorCol   int    `json:"cursor_col,omitempty"`
	Lines       int    `json:"lines,omitempty"`
	TotalLines  int    `json:"total_lines,omitempty"`
	Dropped     uint64 `json:"dropped_bytes,omitempty"`
	HumanLocked bool   `json:"human_locked,omitempty"`
	CWD         string `json:"cwd,omitempty"`
	ShellState  string `json:"shell_state,omitempty"`
	Matched     bool   `json:"matched,omitempty"`
	TimedOut    bool   `json:"timed_out,omitempty"`
}

// ReadViewOpts selects how terminal output is sliced for token-efficient AI consumption.
type ReadViewOpts struct {
	View    string
	Since   uint64
	Lines   int
	Start   int
	End     int
	Pattern string
}

func initTerminalEmulator(se *sessionEntry, cols, rows int) {
	emu := vt.NewSafeEmulator(cols, rows)
	emu.SetScrollbackSize(defaultScrollbackLines)
	emu.SetCallbacks(vt.Callbacks{
		Title: func(title string) {
			se.mu.Lock()
			se.title = strings.TrimSpace(title)
			se.mu.Unlock()
		},
		WorkingDirectory: func(cwd string) {
			cleaned := cleanOSC7Path(cwd)
			if cleaned == "" {
				return
			}
			se.mu.Lock()
			se.cwd = cleaned
			se.mu.Unlock()
		},
	})
	emu.RegisterOscHandler(133, func(data []byte) bool {
		handleOSC133(se, string(data))
		return true
	})
	se.emu = emu
	se.cols = cols
	se.rows = rows
	se.activityCh = make(chan struct{}, 1)
	go drainEmulatorResponses(emu)
}

func drainEmulatorResponses(emu *vt.SafeEmulator) {
	var buf [256]byte
	for {
		if _, err := emu.Read(buf[:]); err != nil {
			return
		}
	}
}

func cleanOSC7Path(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "file://") {
		rest := strings.TrimPrefix(s, "file://")
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			return rest[idx:]
		}
	}
	return s
}

func handleOSC133(se *sessionEntry, payload string) {
	parts := strings.Split(strings.TrimSpace(payload), ";")
	if len(parts) < 2 {
		return
	}
	se.mu.Lock()
	switch parts[1] {
	case "A", "B":
		se.shellState = "prompt"
	case "C":
		se.shellState = "running"
	case "D":
		se.shellState = "prompt"
		if len(parts) >= 3 {
			var code int
			if _, err := fmt.Sscanf(parts[2], "%d", &code); err == nil {
				se.lastCmdExit = &code
			}
		}
	}
	se.mu.Unlock()
}

func (se *sessionEntry) signalActivity() {
	if se.activityCh == nil {
		return
	}
	select {
	case se.activityCh <- struct{}{}:
	default:
	}
}

func (se *sessionEntry) writeEmulator(p []byte) {
	se.emuMu.Lock()
	if se.emu != nil {
		_, _ = se.emu.Write(p)
		se.altScreen.Store(se.emu.IsAltScreen())
	}
	se.emuMu.Unlock()
}

func (se *sessionEntry) resizeEmulator(c, r int) {
	se.emuMu.Lock()
	if se.emu != nil {
		se.emu.Resize(c, r)
	}
	se.emuMu.Unlock()
}

func (se *sessionEntry) closeEmulator() {
	se.emuMu.Lock()
	if se.emu != nil {
		_ = se.emu.Close()
	}
	se.emuMu.Unlock()
}

func (se *sessionEntry) snapshotLines() []string {
	se.emuMu.Lock()
	if se.emu == nil {
		se.emuMu.Unlock()
		return splitTrimmedLines(StripANSI(string(se.log.Snapshot())))
	}
	sb := se.emu.Scrollback()
	sbLen := sb.Len()
	screenLines := splitScreenLines(se.emu.String())
	out := make([]string, 0, sbLen+len(screenLines))
	for i := range sbLen {
		out = append(out, strings.TrimRight(sb.Line(i).String(), " \t"))
	}
	se.emuMu.Unlock()
	out = append(out, screenLines...)
	return trimTrailingBlankLines(out)
}

func (se *sessionEntry) renderScreenText() (string, int, int, bool) {
	se.emuMu.Lock()
	if se.emu == nil {
		se.emuMu.Unlock()
		lines := splitTrimmedLines(StripANSI(se.log.Tail(8192)))
		return strings.Join(lines, "\n"), 0, 0, false
	}
	raw := se.emu.String()
	pos := se.emu.CursorPosition()
	alt := se.emu.IsAltScreen()
	se.emuMu.Unlock()
	lines := trimTrailingBlankLines(splitScreenLines(raw))
	return strings.Join(lines, "\n"), pos.Y + 1, pos.X + 1, alt
}

func splitScreenLines(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	parts := strings.Split(raw, "\n")
	for i, l := range parts {
		parts[i] = strings.TrimRight(l, " \t")
	}
	return parts
}

func splitTrimmedLines(raw string) []string {
	if raw == "" {
		return nil
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	return trimTrailingBlankLines(strings.Split(raw, "\n"))
}

func trimTrailingBlankLines(lines []string) []string {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[:end]
}

// ConfigurePersistence attaches an optional SQLite terminal persistence adapter.
func (m *Manager) ConfigurePersistence(tp TerminalPersistence) {
	m.mu.Lock()
	m.termPersist = tp
	m.mu.Unlock()
}

// SetSessionName assigns an optional human-friendly label to an interactive session.
func (m *Manager) SetSessionName(id, name string) (SessionSnapshot, error) {
	se, err := m.lookup(id)
	if err != nil {
		return SessionSnapshot{}, err
	}
	se.mu.Lock()
	se.name = strings.TrimSpace(name)
	se.mu.Unlock()
	m.persistSessionMeta(se)
	m.notify()
	return se.snapshot(), nil
}

// SetHumanLock toggles interactive user takeover for a terminal session.
func (m *Manager) SetHumanLock(id string, locked bool) (SessionSnapshot, error) {
	se, err := m.lookup(id)
	if err != nil {
		return SessionSnapshot{}, err
	}
	se.mu.Lock()
	se.humanLocked = locked
	if locked {
		se.owner = "user"
	} else if se.owner == "user" {
		se.owner = "shared"
	}
	se.mu.Unlock()
	m.notify()
	return se.snapshot(), nil
}

// HasNotices reports whether any terminal completion notices are pending (lock-free).
func (m *Manager) HasNotices() bool {
	return m != nil && m.noticeCount.Load() > 0
}

// DrainNotices returns and clears all pending terminal completion notices.
func (m *Manager) DrainNotices() []TerminalNotice {
	if !m.HasNotices() {
		return nil
	}
	m.noticeMu.Lock()
	out := m.notices
	m.notices = nil
	m.noticeCount.Store(0)
	m.noticeMu.Unlock()
	return out
}

func (m *Manager) pushNotice(n TerminalNotice) {
	m.noticeMu.Lock()
	if len(m.notices) >= 16 {
		m.notices = m.notices[1:]
	}
	m.notices = append(m.notices, n)
	m.noticeCount.Store(int64(len(m.notices)))
	m.noticeMu.Unlock()
}

// FormatTerminalNotices formats pending terminal exit notices for MCP response injection.
func FormatTerminalNotices(notices []TerminalNotice) string {
	if len(notices) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, n := range notices {
		label := n.SessionID
		if n.Name != "" {
			label += " (" + n.Name + ")"
		}
		if n.Profile != "" {
			label += " @" + n.Profile
		}
		fmt.Fprintf(&sb, "[Terminal: %s %s exit=%d seq=%d at %s]\n", label, n.Status, n.ExitCode, n.Seq, n.At)
	}
	return sb.String()
}

// RespawnSession restarts an exited or persisted terminal session using its saved target/CWD/command.
func (m *Manager) RespawnSession(ctx context.Context, id, defaultDir string) (SessionSnapshot, error) {
	snap, ok := m.lookupSnapshotOrPersisted(id)
	if !ok {
		return SessionSnapshot{}, fmt.Errorf("session %s not found", id)
	}
	dir := snap.CWD
	if dir == "" {
		dir = defaultDir
	}
	if snap.Kind == "ssh" || snap.Profile != "" {
		return m.StartWebSession(ctx, "ssh", snap.Profile, dir, snap.Cols, snap.Rows)
	}
	cols, rows := clampTermSize(snap.Cols, snap.Rows)
	defShell, _, _, _, _ := m.terminalDefaults()
	cmd := strings.TrimSpace(snap.Command)
	if cmd == "" {
		cmd = defaultInteractiveShell(defShell)
	}
	newSnap, _, err := m.startPTYSessionElevated(cmd, dir, 0, cols, rows, snap.Elevated)
	if err != nil {
		return SessionSnapshot{}, err
	}
	if snap.Name != "" {
		if se, lErr := m.lookup(newSnap.ID); lErr == nil {
			se.mu.Lock()
			se.name = snap.Name
			se.mu.Unlock()
			newSnap = se.snapshot()
		}
	}
	return newSnap, nil
}

func (m *Manager) lookupSnapshotOrPersisted(id string) (SessionSnapshot, bool) {
	if se, err := m.lookup(id); err == nil {
		return se.snapshot(), true
	}
	m.mu.RLock()
	tp := m.termPersist
	m.mu.RUnlock()
	if tp != nil {
		return tp.LoadTerminalSession(id)
	}
	return SessionSnapshot{}, false
}

func (m *Manager) persistSessionMeta(se *sessionEntry) {
	m.mu.RLock()
	tp := m.termPersist
	m.mu.RUnlock()
	if tp != nil {
		tp.SaveTerminalSession(se.snapshot())
	}
}

func (m *Manager) flushTranscriptChunk(se *sessionEntry, force bool) {
	m.mu.RLock()
	tp := m.termPersist
	m.mu.RUnlock()
	if tp == nil {
		se.mu.Lock()
		se.persistBuf = nil
		se.mu.Unlock()
		return
	}
	se.mu.Lock()
	if len(se.persistBuf) == 0 || (!force && len(se.persistBuf) < persistFlushBytes && time.Since(se.lastPersist) < 2*time.Second) {
		se.mu.Unlock()
		return
	}
	chunk := StripANSI(string(se.persistBuf))
	se.persistBuf = se.persistBuf[:0]
	se.lastPersist = time.Now()
	id := se.id
	se.mu.Unlock()
	if strings.TrimSpace(chunk) != "" {
		tp.SaveTerminalChunk(id, time.Now().UTC().Format(time.RFC3339), chunk)
	}
}

// EncodeKeys converts named key tokens (e.g. "Ctrl+C", "Enter", "Up") into terminal byte sequences.
func EncodeKeys(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(translateKeyToken(k))
	}
	return sb.String()
}

var namedKeyMap = map[string]string{
	"enter": "\r", "return": "\r", "tab": "\t", "esc": "\x1b", "escape": "\x1b",
	"space": " ", "backspace": "\x7f", "delete": "\x1b[3~",
	"up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
	"home": "\x1b[H", "end": "\x1b[F", "pgup": "\x1b[5~", "pageup": "\x1b[5~",
	"pgdn": "\x1b[6~", "pagedown": "\x1b[6~",
	"ctrl+c": "\x03", "ctrl+d": "\x04", "ctrl+z": "\x1a", "ctrl+l": "\x0c",
	"ctrl+a": "\x01", "ctrl+e": "\x05", "ctrl+u": "\x15", "ctrl+k": "\x0b",
	"ctrl+w": "\x17", "ctrl+r": "\x12", "ctrl+\\": "\x1c",
}

func translateKeyToken(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if seq, ok := namedKeyMap[norm]; ok {
		return seq
	}
	if strings.HasPrefix(norm, "ctrl+") && len(norm) == 6 {
		ch := norm[5]
		if ch >= 'a' && ch <= 'z' {
			return string(rune(ch - 'a' + 1))
		}
	}
	return raw
}

func (m *Manager) waitForSession(ctx context.Context, se *sessionEntry, since uint64, waitMs, idleMs int, waitFor string) (bool, bool, error) {
	re, err := compileWaitPattern(waitFor)
	if err != nil {
		return false, false, err
	}
	maxWait := clampSmartWait(waitMs, re != nil)
	settle := clampIdleMs(idleMs, re != nil)
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()

	it := newIdleTracker(settle)
	defer it.stop()
	if re == nil && se.log.TotalBytes() > since {
		it.reset()
	}
	return runWaitLoop(ctx, se, since, re, deadline.C, it)
}

func compileWaitPattern(waitFor string) (*regexp.Regexp, error) {
	q := strings.TrimSpace(waitFor)
	if q == "" {
		return nil, nil
	}
	re, err := regexp.Compile(q)
	if err != nil {
		return nil, fmt.Errorf("invalid wait_for regex: %w", err)
	}
	return re, nil
}

type idleTracker struct {
	settle time.Duration
	timer  *time.Timer
	ch     <-chan time.Time
}

func newIdleTracker(settle time.Duration) *idleTracker {
	return &idleTracker{settle: settle}
}

func (it *idleTracker) reset() {
	if it.settle <= 0 {
		return
	}
	if it.timer == nil {
		it.timer = time.NewTimer(it.settle)
		it.ch = it.timer.C
		return
	}
	if !it.timer.Stop() {
		select {
		case <-it.timer.C:
		default:
		}
	}
	it.timer.Reset(it.settle)
}

func (it *idleTracker) stop() {
	if it.timer != nil {
		it.timer.Stop()
	}
}

func runWaitLoop(ctx context.Context, se *sessionEntry, since uint64, re *regexp.Regexp, deadlineCh <-chan time.Time, it *idleTracker) (bool, bool, error) {
	for {
		if matched, done := checkWaitReady(se, since, re); done {
			return matched, false, nil
		}
		select {
		case <-ctx.Done():
			return false, true, nil
		case <-deadlineCh:
			return checkWaitMatch(se, since, re), true, nil
		case <-it.ch:
			if re == nil && se.log.TotalBytes() > since {
				return false, false, nil
			}
		case <-se.activityCh:
			onWaitActivity(se, since, re, it)
		}
	}
}

func checkWaitReady(se *sessionEntry, since uint64, re *regexp.Regexp) (matched, done bool) {
	if se.isTerminalDone() {
		return checkWaitMatch(se, since, re), true
	}
	if re != nil && checkWaitMatch(se, since, re) {
		return true, true
	}
	return false, false
}

func onWaitActivity(se *sessionEntry, since uint64, re *regexp.Regexp, it *idleTracker) {
	if re == nil && se.log.TotalBytes() > since {
		it.reset()
	}
}

func (se *sessionEntry) isTerminalDone() bool {
	se.mu.Lock()
	done := se.status != "running"
	se.mu.Unlock()
	return done
}

func checkWaitMatch(se *sessionEntry, since uint64, re *regexp.Regexp) bool {
	if re == nil {
		return false
	}
	delta, _, _ := se.log.ReadFromSeq(since)
	if re.MatchString(StripANSI(delta)) {
		return true
	}
	screen, _, _, _ := se.renderScreenText()
	return re.MatchString(screen)
}

func clampSmartWait(waitMs int, hasPattern bool) time.Duration {
	if waitMs < 0 {
		return 0
	}
	if waitMs == 0 {
		if hasPattern {
			return 5 * time.Second
		}
		return 300 * time.Millisecond
	}
	if waitMs > maxWaitActionMs {
		return time.Duration(maxWaitActionMs) * time.Millisecond
	}
	return time.Duration(waitMs) * time.Millisecond
}

func clampIdleMs(idleMs int, hasPattern bool) time.Duration {
	if hasPattern || idleMs < 0 {
		return 0
	}
	if idleMs == 0 {
		return defaultIdleMs * time.Millisecond
	}
	if idleMs > 5000 {
		return 5 * time.Second
	}
	return time.Duration(idleMs) * time.Millisecond
}

func (m *Manager) renderSessionView(se *sessionEntry, opts ReadViewOpts, matched, timedOut bool) string {
	se.mu.Lock()
	se.lastAIAt = time.Now()
	se.mu.Unlock()

	snap := se.snapshot()
	view := strings.ToLower(strings.TrimSpace(opts.View))
	if view == "" {
		view = chooseAutoView(snap.AltScreen, opts)
	}
	hdr := TerminalResponseHeader{
		OK: true, ID: snap.ID, Name: snap.Name, Kind: snap.Kind, Profile: snap.Profile,
		Status: snap.Status, ExitCode: snap.ExitCode, Cols: snap.Cols, Rows: snap.Rows,
		Seq: snap.Seq, View: view, AltScreen: snap.AltScreen, HumanLocked: snap.HumanLocked,
		CWD: snap.CWD, ShellState: snap.ShellState, Matched: matched, TimedOut: timedOut,
	}
	body := extractSessionViewBody(se, view, opts, &hdr)
	b, _ := json.Marshal(hdr)
	if body == "" {
		return string(b)
	}
	return string(b) + "\n" + body
}

func chooseAutoView(altScreen bool, opts ReadViewOpts) string {
	switch {
	case opts.Pattern != "":
		return "search"
	case opts.Start > 0 || opts.End > 0:
		return "range"
	case altScreen:
		return "screen"
	case opts.Since > 0:
		return "delta"
	default:
		return "tail"
	}
}

func extractSessionViewBody(se *sessionEntry, view string, opts ReadViewOpts, hdr *TerminalResponseHeader) string {
	switch view {
	case "screen":
		txt, row, col, alt := se.renderScreenText()
		hdr.CursorRow, hdr.CursorCol, hdr.AltScreen = row, col, alt
		hdr.Lines = countNonEmptyLines(txt)
		return txt
	case "delta":
		raw, nextSeq, dropped := se.log.ReadFromSeq(opts.Since)
		hdr.Seq = nextSeq
		hdr.Dropped = dropped
		txt := strings.TrimRight(StripANSI(raw), "\r\n")
		hdr.Lines = countNonEmptyLines(txt)
		return txt
	case "range":
		return extractRangeView(se.snapshotLines(), opts.Start, opts.End, hdr)
	case "search":
		return extractSearchView(se.snapshotLines(), opts.Pattern, hdr)
	default:
		return extractTailView(se.snapshotLines(), opts.Lines, hdr)
	}
}

func extractTailView(lines []string, n int, hdr *TerminalResponseHeader) string {
	hdr.TotalLines = len(lines)
	if n <= 0 {
		n = defaultTailLines
	}
	if n > 500 {
		n = 500
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	hdr.Lines = len(lines)
	return strings.Join(lines, "\n")
}

func extractRangeView(lines []string, start, end int, hdr *TerminalResponseHeader) string {
	hdr.TotalLines = len(lines)
	if len(lines) == 0 {
		return ""
	}
	if start < 1 {
		start = 1
	}
	if end <= 0 || end > len(lines) {
		end = len(lines)
	}
	if start > end {
		return ""
	}
	var sb strings.Builder
	for i := start - 1; i < end; i++ {
		fmt.Fprintf(&sb, "%d | %s\n", i+1, lines[i])
	}
	hdr.Lines = end - start + 1
	return strings.TrimRight(sb.String(), "\n")
}

func extractSearchView(lines []string, pattern string, hdr *TerminalResponseHeader) string {
	hdr.TotalLines = len(lines)
	q := strings.TrimSpace(pattern)
	if q == "" || len(lines) == 0 {
		return ""
	}
	re, err := regexp.Compile("(?i)" + q)
	lowQ := strings.ToLower(q)
	var sb strings.Builder
	hits := 0
	for i, l := range lines {
		matched := (err == nil && re.MatchString(l)) || (err != nil && strings.Contains(strings.ToLower(l), lowQ))
		if !matched {
			continue
		}
		fmt.Fprintf(&sb, "%d | %s\n", i+1, l)
		hits++
		if hits >= maxSearchHits {
			break
		}
	}
	hdr.Lines = hits
	return strings.TrimRight(sb.String(), "\n")
}

func countNonEmptyLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// assertAIAllowed enforces the WebUI Human Lock before AI-initiated session mutations.
func (se *sessionEntry) assertAIAllowed() error {
	se.mu.Lock()
	locked := se.humanLocked
	id := se.id
	se.mu.Unlock()
	if locked {
		return fmt.Errorf("user has interactive control of session %s (human lock active)", id)
	}
	return nil
}

// writeUserInput writes keystrokes from the WebUI user without tripping the human lock.
func writeToSessionRaw(se *sessionEntry, data string) error {
	if se.stdin == nil {
		return fmt.Errorf("session %s does not accept stdin", se.id)
	}
	_, err := io.WriteString(se.stdin, data)
	return err
}
