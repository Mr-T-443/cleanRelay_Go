package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"cleanrelay/internal/config"
	"cleanrelay/internal/telemetry"

	"github.com/aymanbagabas/go-pty"
)

// StripANSI removes ANSI/VT100 escape sequences in a single linear pass.
// Zero allocations when input contains no ESC (0x1b) byte.
func StripANSI(s string) string {
	esc := strings.IndexByte(s, 0x1b)
	if esc < 0 {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	i := 0
	for esc >= 0 {
		sb.WriteString(s[i : i+esc])
		i += esc
		i = skipANSISequence(s, i)
		esc = strings.IndexByte(s[i:], 0x1b)
	}
	sb.WriteString(s[i:])
	return sb.String()
}

func skipANSISequence(s string, i int) int {
	n := len(s)
	if i+1 >= n {
		return n
	}
	switch s[i+1] {
	case '[':
		return skipCSISequence(s, i+2)
	case ']':
		return skipOSCSequence(s, i+2)
	default:
		if s[i+1] >= '@' && s[i+1] <= '_' {
			return i + 2
		}
		return i + 1
	}
}

func skipCSISequence(s string, j int) int {
	for j < len(s) {
		c := s[j]
		j++
		if c >= '@' && c <= '~' {
			break
		}
	}
	return j
}

func skipOSCSequence(s string, j int) int {
	for j < len(s) {
		if s[j] == 0x07 {
			return j + 1
		}
		if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
			return j + 2
		}
		j++
	}
	return j
}

const (
	maxLogBytes       = 250_000
	defaultTimeoutSec = 120
	maxTimeoutSec     = 600
	defaultTermCols   = 120
	defaultTermRows   = 40
)

type ProfileLookup func(name string) (config.SSHProfile, bool)

type ExecParams struct {
	Cmd        string `json:"cmd,omitempty"`
	Action     string `json:"action,omitempty"` // run (default) | start | send | read | resize | signal | list | kill | kill_elevated
	ID         string `json:"id,omitempty"`
	Input      string `json:"input,omitempty"`
	Signal     string `json:"signal,omitempty"`
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
	Elevated   bool   `json:"elevated,omitempty"`
	TimeoutSec int    `json:"timeout,omitempty"`
	WaitMs     int    `json:"wait_ms,omitempty"`
	PTY        *bool  `json:"pty,omitempty"`
	Dir        string `json:"dir,omitempty"`
	// Unified target ("local" or SSH profile name) or optional ad-hoc SSH target parameters
	Target          string `json:"target,omitempty"`
	Profile         string `json:"profile,omitempty"`
	Host            string `json:"host,omitempty"`
	User            string `json:"user,omitempty"`
	Port            int    `json:"port,omitempty"`
	Password        string `json:"password,omitempty"`
	Passphrase      string `json:"passphrase,omitempty"`
	KeyPath           string `json:"key_path,omitempty"`
	DefaultCWD        string `json:"default_cwd,omitempty"`
	ConnectTimeoutSec int    `json:"connect_timeout_sec,omitempty"`
	AllowSudo         bool   `json:"-"`
	InsecureHostKey   bool   `json:"insecure_host_key,omitempty"`
}

type SessionSnapshot struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // pty | pipe | ssh
	Profile   string    `json:"profile,omitempty"`
	Command   string    `json:"command"`
	Host      string    `json:"host,omitempty"`
	Status    string    `json:"status"` // running | exited | stopped
	Elevated  bool      `json:"elevated,omitempty"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type ringBuffer struct {
	mu       sync.Mutex
	buf      []byte
	capBytes int
}

func (r *ringBuffer) limit() int {
	if r.capBytes > 0 {
		return r.capBytes
	}
	return maxLogBytes
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, p...)
	lim := r.limit()
	if len(r.buf) > lim {
		r.buf = slices.Clone(r.buf[len(r.buf)-lim:])
	}
	r.mu.Unlock()
	return len(p), nil
}

func (r *ringBuffer) ReadFrom(offset int) (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if offset < 0 || offset > len(r.buf) {
		offset = 0
	}
	return string(r.buf[offset:]), len(r.buf)
}

func (r *ringBuffer) Tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) <= n {
		return string(r.buf)
	}
	return string(r.buf[len(r.buf)-n:])
}

func (r *ringBuffer) Snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.buf)
}

type sessionEntry struct {
	mu        sync.Mutex
	id        string
	kind      string
	profile   string
	command   string
	host      string
	status    string
	elevated  bool
	exitCode  *int
	startedAt time.Time
	readPos   int
	log       ringBuffer
	stdin     io.WriteCloser
	resizer   func(cols, rows int) error
	signaler  func(sig string) error
	closer    func()
	subs      map[uint64]chan []byte
	subSeq    uint64
}

func (se *sessionEntry) Write(p []byte) (int, error) {
	_, _ = se.log.Write(p)
	se.mu.Lock()
	for _, ch := range se.subs {
		cp := slices.Clone(p)
		select {
		case ch <- cp:
		default:
		}
	}
	se.mu.Unlock()
	return len(p), nil
}

type Manager struct {
	mu             sync.RWMutex
	sessions       map[string]*sessionEntry
	seq            atomic.Uint64
	onChange       func()
	hub            *telemetry.Hub
	profileLookup  ProfileLookup
	sudoConfigFn   func() (bool, string)
	knownHostsPath string
	pool           *sshPool
	defaultTimeout int
	maxTimeout     int
	termCfg        config.TerminalConfig
}

// ConfigureLimits applies command timeout defaults from config.ini.
func (m *Manager) ConfigureLimits(defaultTimeoutSec, maxTimeoutSec int) {
	m.mu.Lock()
	if defaultTimeoutSec > 0 {
		m.defaultTimeout = defaultTimeoutSec
	}
	if maxTimeoutSec > 0 {
		m.maxTimeout = maxTimeoutSec
	}
	m.mu.Unlock()
}

// ConfigureTerminal applies PTY defaults, ring buffer size, and session cap from config.ini.
func (m *Manager) ConfigureTerminal(cfg config.TerminalConfig) {
	m.mu.Lock()
	m.termCfg = cfg
	m.mu.Unlock()
}

func (m *Manager) clampCmdTimeout(sec int) time.Duration {
	m.mu.RLock()
	def, mx := m.defaultTimeout, m.maxTimeout
	m.mu.RUnlock()
	if def <= 0 {
		def = defaultTimeoutSec
	}
	if mx <= 0 {
		mx = maxTimeoutSec
	}
	if sec <= 0 {
		sec = def
	}
	if sec > mx {
		sec = mx
	}
	return time.Duration(sec) * time.Second
}

func (m *Manager) terminalDefaults() (string, int, int, int, int) {
	m.mu.RLock()
	tc := m.termCfg
	m.mu.RUnlock()
	cols := tc.DefaultCols
	if cols < 20 || cols > 500 {
		cols = defaultTermCols
	}
	rows := tc.DefaultRows
	if rows < 10 || rows > 200 {
		rows = defaultTermRows
	}
	ring := tc.RingBytes
	if ring < 4096 {
		ring = maxLogBytes
	}
	maxTerms := tc.MaxTerminals
	if maxTerms <= 0 {
		maxTerms = 32
	}
	return strings.TrimSpace(tc.DefaultShell), cols, rows, ring, maxTerms
}

// ConfigureSudo registers a live provider for global allow_sudo and sudo_command settings.
func (m *Manager) ConfigureSudo(fn func() (bool, string)) {
	m.mu.Lock()
	m.sudoConfigFn = fn
	m.mu.Unlock()
}

func (m *Manager) sudoPolicy() (bool, string) {
	m.mu.RLock()
	fn := m.sudoConfigFn
	m.mu.RUnlock()
	if fn == nil {
		return false, "sudo -n"
	}
	allow, cmd := fn()
	if strings.TrimSpace(cmd) == "" {
		cmd = "sudo -n"
	}
	return allow, cmd
}

func NewManager(onChange func()) *Manager {
	return &Manager{
		sessions: make(map[string]*sessionEntry),
		onChange: onChange,
		pool:     newSSHPool(),
	}
}

// ConfigureSSH injects telemetry, saved SSH profile lookup, and app-local known_hosts storage.
func (m *Manager) ConfigureSSH(hub *telemetry.Hub, knownHostsPath string, lookup ProfileLookup) {
	m.mu.Lock()
	m.hub = hub
	m.knownHostsPath = knownHostsPath
	m.profileLookup = lookup
	m.mu.Unlock()
}

func (m *Manager) logSSH(lvl telemetry.Level, format string, args ...any) {
	m.mu.RLock()
	hub := m.hub
	m.mu.RUnlock()
	if hub != nil {
		hub.Log(lvl, "SSH", format, args...)
	}
}

// ResolvedSSHTarget returns any resolved SSH profile name and user@host:port target for audit telemetry.
func (m *Manager) ResolvedSSHTarget(p ExecParams) (string, string) {
	resolved, err := m.resolveSSHParams(p)
	if err != nil || resolved.Host == "" {
		return strings.TrimSpace(p.Profile), strings.TrimSpace(p.Host)
	}
	u, hp := parseSSHTarget(resolved.User, resolved.Host, resolved.Port)
	return resolved.Profile, u + "@" + hp
}

func (m *Manager) Execute(ctx context.Context, p ExecParams, defaultDir string) (string, error) {
	if p.Profile == "" && IsRemoteTarget(p.Target) {
		p.Profile = strings.TrimSpace(p.Target)
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		action = "run"
	}
	if action == "run" || action == "start" {
		resolved, err := m.resolveSSHParams(p)
		if err != nil {
			return "", err
		}
		if resolved.Host != "" {
			if resolved.Elevated {
				var wrapErr error
				resolved.Cmd, wrapErr = m.wrapElevatedCommand(resolved.Cmd, resolved.AllowSudo, resolved.Profile)
				if wrapErr != nil {
					return "", wrapErr
				}
			}
			return m.execSSH(ctx, action, resolved)
		}
	}
	return m.executeLocal(ctx, action, p, defaultDir)
}

func (m *Manager) wrapElevatedCommand(cmd string, profileAllowed bool, target string) (string, error) {
	globalAllow, sudoCmd := m.sudoPolicy()
	allowed := globalAllow
	if target != "" {
		allowed = globalAllow || profileAllowed
	}
	if !allowed {
		return "", errors.New("elevated execution denied: set allow_sudo = true in config.ini, CLI -allow-sudo, or WebUI Settings")
	}
	if strings.TrimSpace(cmd) == "" {
		return sudoCmd + " -s", nil
	}
	return fmt.Sprintf("%s sh -c %s", sudoCmd, ShellQuote(cmd)), nil
}

func (m *Manager) resolveSSHParams(p ExecParams) (ExecParams, error) {
	name := strings.TrimSpace(p.Profile)
	if name == "" {
		return p, nil
	}
	m.mu.RLock()
	lookup := m.profileLookup
	m.mu.RUnlock()
	if lookup == nil {
		return p, fmt.Errorf("SSH profile %q cannot be resolved (profile store not configured)", name)
	}
	prof, ok := lookup(name)
	if !ok {
		return p, fmt.Errorf("unknown SSH profile %q", name)
	}
	return mergeExecProfile(p, prof), nil
}

func mergeExecProfile(p ExecParams, prof config.SSHProfile) ExecParams {
	out := p
	out.Profile = prof.Name
	if out.Host == "" {
		out.Host = prof.Host
	}
	if out.User == "" {
		out.User = prof.User
	}
	if out.Port <= 0 {
		out.Port = prof.Port
	}
	if out.KeyPath == "" {
		out.KeyPath = prof.KeyPath
	}
	if out.Passphrase == "" {
		out.Passphrase = prof.Passphrase
	}
	if out.Password == "" {
		out.Password = prof.Password
	}
	if out.DefaultCWD == "" {
		out.DefaultCWD = prof.DefaultCWD
	}
	if out.ConnectTimeoutSec <= 0 {
		out.ConnectTimeoutSec = prof.ConnectTimeoutSec
	}
	out.AllowSudo = prof.AllowSudo
	if !out.InsecureHostKey {
		out.InsecureHostKey = prof.InsecureHostKey
	}
	return out
}

func (m *Manager) executeLocal(ctx context.Context, action string, p ExecParams, defaultDir string) (string, error) {
	switch action {
	case "run":
		return m.runOnce(ctx, p, defaultDir)
	case "start":
		_, defCols, defRows, _, _ := m.terminalDefaults()
		cols, rows := clampTermSizeWithDefault(p.Cols, p.Rows, defCols, defRows)
		return m.startLocalSession(p, defaultDir, cols, rows)
	case "send":
		return m.sendToSession(p.ID, p.Input, p.WaitMs)
	case "read":
		return m.readSession(p.ID)
	case "list":
		return formatSessionList(m.List()), nil
	default:
		return m.executeLocalControl(action, p)
	}
}

func (m *Manager) executeLocalControl(action string, p ExecParams) (string, error) {
	switch action {
	case "resize":
		if err := m.Resize(p.ID, p.Cols, p.Rows); err != nil {
			return "", err
		}
		return fmt.Sprintf("Resized %s to %dx%d", p.ID, p.Cols, p.Rows), nil
	case "signal":
		if err := m.Signal(p.ID, p.Signal); err != nil {
			return "", err
		}
		return fmt.Sprintf("Sent signal %s to %s", p.Signal, p.ID), nil
	case "kill":
		return "Stopped " + p.ID, m.Kill(p.ID)
	case "kill_elevated":
		return fmt.Sprintf("Stopped %d elevated session(s)", m.KillElevated()), nil
	default:
		return "", fmt.Errorf("unknown exec action %q (use run, start, send, read, resize, signal, list, kill, kill_elevated)", action)
	}
}

// StartWebSession starts an interactive local PTY or SSH profile shell for the WebUI terminal.
func (m *Manager) StartWebSession(ctx context.Context, target, profileName, dir string, cols, rows int) (SessionSnapshot, error) {
	defShell, defCols, defRows, _, _ := m.terminalDefaults()
	cols, rows = clampTermSizeWithDefault(cols, rows, defCols, defRows)
	if strings.EqualFold(target, "ssh") || profileName != "" {
		p, err := m.resolveSSHParams(ExecParams{Profile: profileName, Action: "start"})
		if err != nil {
			return SessionSnapshot{}, err
		}
		if p.Host == "" {
			return SessionSnapshot{}, errors.New("SSH profile is required")
		}
		se, _, err := m.dialAndStartSSHShell(ctx, p, cols, rows, 0)
		if err != nil {
			return SessionSnapshot{}, err
		}
		return se.snapshot(), nil
	}
	command := defaultInteractiveShell(defShell)
	snap, _, err := m.startPTYSession(command, dir, 0, cols, rows)
	if err == nil {
		return snap, nil
	}
	snap, _, err = m.startPipeSession(command, dir, 0)
	return snap, err
}

// SubscribeSession replays buffered output and opens a live output stream for a session.
func (m *Manager) SubscribeSession(id string) ([]byte, <-chan []byte, func(), SessionSnapshot, error) {
	se, err := m.lookup(id)
	if err != nil {
		return nil, nil, nil, SessionSnapshot{}, err
	}
	ch := make(chan []byte, 128)
	se.mu.Lock()
	if se.subs == nil {
		se.subs = make(map[uint64]chan []byte)
	}
	se.subSeq++
	sid := se.subSeq
	se.subs[sid] = ch
	se.mu.Unlock()
	replay := se.log.Snapshot()
	unsub := func() {
		se.mu.Lock()
		if existing, ok := se.subs[sid]; ok {
			delete(se.subs, sid)
			close(existing)
		}
		se.mu.Unlock()
	}
	return replay, ch, unsub, se.snapshot(), nil
}

// WriteInput forwards raw terminal keystrokes into a running session without delay.
func (m *Manager) WriteInput(id, data string) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	if se.stdin == nil {
		return fmt.Errorf("session %s does not accept stdin", id)
	}
	_, err = io.WriteString(se.stdin, data)
	return err
}

// Resize updates the PTY dimensions of an active local or SSH terminal session.
func (m *Manager) Resize(id string, cols, rows int) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	if se.resizer == nil {
		return nil
	}
	c, r := clampTermSize(cols, rows)
	return se.resizer(c, r)
}

// Signal delivers a POSIX signal or terminal control sequence (SIGINT, EOF, SIGTERM, SIGKILL, SIGHUP).
func (m *Manager) Signal(id, sig string) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	norm := normalizeSignalName(sig)
	if ctrl, ok := signalControlByte(norm); ok && se.stdin != nil {
		_, err = io.WriteString(se.stdin, ctrl)
		return err
	}
	if se.signaler != nil {
		return se.signaler(norm)
	}
	if norm == "SIGKILL" || norm == "SIGTERM" {
		return m.Kill(id)
	}
	return fmt.Errorf("signal %q unsupported for session %s", sig, id)
}

func normalizeSignalName(sig string) string {
	switch strings.ToUpper(strings.TrimSpace(sig)) {
	case "", "INT", "SIGINT", "CTRL+C":
		return "SIGINT"
	case "EOF", "CTRL+D":
		return "EOF"
	case "TERM", "SIGTERM":
		return "SIGTERM"
	case "KILL", "SIGKILL":
		return "SIGKILL"
	case "HUP", "SIGHUP":
		return "SIGHUP"
	default:
		return strings.ToUpper(strings.TrimSpace(sig))
	}
}

func signalControlByte(norm string) (string, bool) {
	switch norm {
	case "EOF":
		return "\x04", true
	case "SIGINT":
		return "\x03", true
	default:
		return "", false
	}
}

// KillElevated stops all currently running elevated sessions and returns the count stopped.
func (m *Manager) KillElevated() int {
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

func (m *Manager) runOnce(ctx context.Context, p ExecParams, defaultDir string) (string, error) {
	if strings.TrimSpace(p.Cmd) == "" {
		return "", errors.New("cmd is required")
	}
	rawCmd := p.Cmd
	if p.Elevated {
		var err error
		rawCmd, err = m.wrapElevatedCommand(rawCmd, false, "")
		if err != nil {
			return "", err
		}
	}
	dir := defaultDir
	if p.Dir != "" {
		dir = p.Dir
	}
	timeout := m.clampCmdTimeout(p.TimeoutSec)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	_, _, _, ringCap, _ := m.terminalDefaults()
	cmd := shellCommand(cctx, rawCmd, dir)
	out := ringBuffer{capBytes: ringCap}
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err := cmd.Wait()
	code := extractExitCode(err)
	txt := strings.TrimSpace(out.Tail(ringCap))
	if cctx.Err() == context.DeadlineExceeded {
		txt += fmt.Sprintf("\n[timed out after %s]", timeout)
	}
	if txt == "" {
		txt = "(no output)"
	}
	return fmt.Sprintf("Exit code: %d\n\n%s", code, txt), nil
}

func (m *Manager) startLocalSession(p ExecParams, defaultDir string, cols, rows int) (string, error) {
	defShell, _, _, _, _ := m.terminalDefaults()
	command := strings.TrimSpace(p.Cmd)
	if command == "" {
		command = defaultInteractiveShell(defShell)
	}
	if p.Elevated {
		var err error
		command, err = m.wrapElevatedCommand(p.Cmd, false, "")
		if err != nil {
			return "", err
		}
	}
	dir := defaultDir
	if p.Dir != "" {
		dir = p.Dir
	}
	usePTY := p.PTY == nil || *p.PTY
	if usePTY {
		if snap, out, err := m.startPTYSessionElevated(command, dir, p.WaitMs, cols, rows, p.Elevated); err == nil {
			return fmt.Sprintf("Started PTY session %s (%s)\n\n%s", snap.ID, command, StripANSI(out)), nil
		}
	}
	snap, out, err := m.startPipeSessionElevated(command, dir, p.WaitMs, p.Elevated)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Started pipe session %s (%s)\n\n%s", snap.ID, command, StripANSI(out)), nil
}

func (m *Manager) startPTYSession(command, dir string, waitMs, cols, rows int) (SessionSnapshot, string, error) {
	return m.startPTYSessionElevated(command, dir, waitMs, cols, rows, false)
}

func (m *Manager) startPTYSessionElevated(command, dir string, waitMs, cols, rows int, elevated bool) (SessionSnapshot, string, error) {
	pt, err := pty.New()
	if err != nil {
		return SessionSnapshot{}, "", err
	}
	cols, rows = clampTermSize(cols, rows)
	_ = pt.Resize(cols, rows)
	shell, args := shellArgs(command)
	cmd := pt.Command(shell, args...)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		_ = pt.Close()
		return SessionSnapshot{}, "", err
	}

	_, _, _, ringCap, _ := m.terminalDefaults()
	id := fmt.Sprintf("sess-%d", m.seq.Add(1))
	se := &sessionEntry{
		id:        id,
		kind:      "pty",
		command:   command,
		status:    "running",
		elevated:  elevated,
		startedAt: time.Now(),
		log:       ringBuffer{capBytes: ringCap},
		stdin:     pt,
		resizer:   func(c, r int) error { return pt.Resize(c, r) },
		signaler:  func(sig string) error { return sendOSProcessSignal(cmd.Process, sig) },
		closer: func() {
			_ = pt.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		},
	}
	m.registerSession(se)
	go func() { _, _ = io.Copy(se, pt) }()
	go func() {
		err := cmd.Wait()
		_ = pt.Close()
		m.finishSession(se, extractExitCode(err))
	}()

	if waitMs >= 0 {
		time.Sleep(clampWait(waitMs))
	}
	out, _ := m.drainNew(se)
	return se.snapshot(), out, nil
}

func (m *Manager) startPipeSession(command, dir string, waitMs int) (SessionSnapshot, string, error) {
	return m.startPipeSessionElevated(command, dir, waitMs, false)
}

func (m *Manager) startPipeSessionElevated(command, dir string, waitMs int, elevated bool) (SessionSnapshot, string, error) {
	cmd := shellCommand(context.Background(), command, dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return SessionSnapshot{}, "", err
	}
	_, _, _, ringCap, _ := m.terminalDefaults()
	id := fmt.Sprintf("sess-%d", m.seq.Add(1))
	se := &sessionEntry{
		id:        id,
		kind:      "pipe",
		command:   command,
		status:    "running",
		elevated:  elevated,
		startedAt: time.Now(),
		log:       ringBuffer{capBytes: ringCap},
		stdin:     stdin,
		signaler:  func(sig string) error { return sendOSProcessSignal(cmd.Process, sig) },
		closer: func() {
			_ = stdin.Close()
			killProcessTree(cmd)
		},
	}
	cmd.Stdout = se
	cmd.Stderr = se
	if err := cmd.Start(); err != nil {
		return SessionSnapshot{}, "", err
	}
	m.registerSession(se)
	go func() {
		err := cmd.Wait()
		m.finishSession(se, extractExitCode(err))
	}()
	time.Sleep(clampWait(waitMs))
	out, _ := m.drainNew(se)
	return se.snapshot(), out, nil
}

func (m *Manager) sendToSession(id, input string, waitMs int) (string, error) {
	se, err := m.lookup(id)
	if err != nil {
		return "", err
	}
	if se.stdin == nil {
		return "", fmt.Errorf("session %s does not accept stdin", id)
	}
	if input != "" {
		if _, err := io.WriteString(se.stdin, input); err != nil {
			return "", err
		}
	}
	time.Sleep(clampWait(waitMs))
	out, st := m.drainNew(se)
	return fmt.Sprintf("%s (%s)\n\n%s", id, st, StripANSI(out)), nil
}

func (m *Manager) readSession(id string) (string, error) {
	se, err := m.lookup(id)
	if err != nil {
		return "", err
	}
	snap := se.snapshot()
	txt := StripANSI(se.log.Tail(12_000))
	if txt == "" {
		txt = "(no output yet)"
	}
	return fmt.Sprintf("%s [%s/%s] %s\n\n%s", snap.ID, snap.Kind, snap.Status, snap.Command, txt), nil
}

func (m *Manager) Kill(id string) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	if se.closer != nil {
		se.closer()
	}
	se.mu.Lock()
	se.status = "stopped"
	se.mu.Unlock()
	m.notify()
	return nil
}

// EvictSSHProfile closes any pooled SSH clients when profile settings change.
func (m *Manager) EvictSSHProfile(name string) {
	if m.pool != nil {
		m.pool.evictProfile(name)
	}
}

func (m *Manager) StopAll() {
	m.mu.RLock()
	list := make([]*sessionEntry, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.RUnlock()
	for _, s := range list {
		if s.closer != nil {
			s.closer()
		}
	}
	if m.pool != nil {
		m.pool.closeAll()
	}
}

// Count returns the number of tracked interactive sessions without cloning or sorting.
func (m *Manager) Count() int {
	m.mu.RLock()
	n := len(m.sessions)
	m.mu.RUnlock()
	return n
}

func (m *Manager) List() []SessionSnapshot {
	m.mu.RLock()
	out := make([]SessionSnapshot, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.snapshot())
	}
	m.mu.RUnlock()
	slices.SortFunc(out, func(a, b SessionSnapshot) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (m *Manager) registerSession(se *sessionEntry) {
	_, _, _, _, maxTerms := m.terminalDefaults()
	m.mu.Lock()
	m.evictStoppedSessionsLocked(maxTerms)
	m.sessions[se.id] = se
	m.mu.Unlock()
	m.notify()
}

func (m *Manager) evictStoppedSessionsLocked(maxTerms int) {
	for len(m.sessions) >= maxTerms {
		oldestID := ""
		var oldestAt time.Time
		for id, s := range m.sessions {
			s.mu.Lock()
			inactive := s.status != "running"
			started := s.startedAt
			s.mu.Unlock()
			if inactive && (oldestID == "" || started.Before(oldestAt)) {
				oldestID = id
				oldestAt = started
			}
		}
		if oldestID == "" {
			return
		}
		delete(m.sessions, oldestID)
	}
}

func (m *Manager) finishSession(se *sessionEntry, code int) {
	se.mu.Lock()
	if se.status == "running" {
		se.status = "exited"
	}
	se.exitCode = &code
	se.mu.Unlock()
	m.notify()
}

func (m *Manager) lookup(id string) (*sessionEntry, error) {
	m.mu.RLock()
	se, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown session: %s", id)
	}
	return se, nil
}

func (m *Manager) drainNew(se *sessionEntry) (string, string) {
	se.mu.Lock()
	pos := se.readPos
	status := se.status
	se.mu.Unlock()
	txt, nextPos := se.log.ReadFrom(pos)
	se.mu.Lock()
	se.readPos = nextPos
	se.mu.Unlock()
	if strings.TrimSpace(txt) == "" {
		return "(no new output)", status
	}
	return txt, status
}

func (se *sessionEntry) snapshot() SessionSnapshot {
	se.mu.Lock()
	defer se.mu.Unlock()
	return SessionSnapshot{
		ID:        se.id,
		Kind:      se.kind,
		Profile:   se.profile,
		Command:   se.command,
		Host:      se.host,
		Status:    se.status,
		Elevated:  se.elevated,
		ExitCode:  se.exitCode,
		StartedAt: se.startedAt,
	}
}

func (m *Manager) notify() {
	if m.onChange != nil {
		m.onChange()
	}
}

func shellArgs(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd.exe", []string{"/d", "/s", "/c", command}
	}
	return "/bin/sh", []string{"-c", command}
}

func defaultInteractiveShell(configured string) string {
	if strings.TrimSpace(configured) != "" {
		return strings.TrimSpace(configured)
	}
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "/bin/sh"
}

func shellCommand(ctx context.Context, command, dir string) *exec.Cmd {
	bin, args := shellArgs(command)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = sanitizedEnv()
	configureCmdProcessGroup(cmd)
	return cmd
}

func sanitizedEnv() []string {
	raw := os.Environ()
	out := make([]string, 0, len(raw))
	for _, kv := range raw {
		if strings.HasPrefix(kv, "WEB2PC_TOKEN=") || strings.HasPrefix(kv, "WEB2PC_CF_TOKEN=") ||
			strings.HasPrefix(kv, "CLEANRELAY_TOKEN=") || strings.HasPrefix(kv, "CLEANRELAY_CF_TOKEN=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func sendOSProcessSignal(proc *os.Process, sig string) error {
	if proc == nil {
		return errors.New("process not running")
	}
	switch sig {
	case "SIGKILL", "KILL":
		return proc.Kill()
	case "SIGTERM", "TERM":
		return proc.Signal(syscall.SIGTERM)
	case "SIGHUP", "HUP":
		return proc.Signal(syscall.SIGHUP)
	default:
		return proc.Signal(os.Interrupt)
	}
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func clampTimeout(sec int) time.Duration {
	if sec <= 0 {
		sec = defaultTimeoutSec
	}
	if sec > maxTimeoutSec {
		sec = maxTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

func clampWait(ms int) time.Duration {
	if ms <= 0 {
		return 250 * time.Millisecond
	}
	if ms > 10_000 {
		return 10 * time.Second
	}
	return time.Duration(ms) * time.Millisecond
}

func clampTermSize(cols, rows int) (int, int) {
	return clampTermSizeWithDefault(cols, rows, defaultTermCols, defaultTermRows)
}

func clampTermSizeWithDefault(cols, rows, defCols, defRows int) (int, int) {
	if cols < 20 || cols > 500 {
		cols = defCols
	}
	if rows < 10 || rows > 200 {
		rows = defRows
	}
	return cols, rows
}

func formatSessionList(list []SessionSnapshot) string {
	if len(list) == 0 {
		return "No active or recent exec sessions."
	}
	var buf bytes.Buffer
	for _, s := range list {
		fmt.Fprintf(&buf, "%s [%s/%s] %s", s.ID, s.Kind, s.Status, s.Command)
		if s.Host != "" {
			fmt.Fprintf(&buf, " @%s", s.Host)
		}
		if s.ExitCode != nil {
			fmt.Fprintf(&buf, " (exit=%d)", *s.ExitCode)
		}
		buf.WriteByte('\n')
	}
	return buf.String()
}
