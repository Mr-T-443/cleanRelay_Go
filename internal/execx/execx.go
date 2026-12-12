package execx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	Action     string `json:"action,omitempty"` // run (default) | list | cancel (aliases: kill, kill_elevated)
	ID         string `json:"id,omitempty"`
	Elevated   bool   `json:"elevated,omitempty"`
	TimeoutSec int    `json:"timeout,omitempty"`
	Dir        string `json:"dir,omitempty"`
	// Unified target ("local" or SSH profile name) or optional ad-hoc SSH target parameters
	Target            string `json:"target,omitempty"`
	Profile           string `json:"profile,omitempty"`
	Host              string `json:"host,omitempty"`
	User              string `json:"user,omitempty"`
	Port              int    `json:"port,omitempty"`
	Password          string `json:"password,omitempty"`
	Passphrase        string `json:"passphrase,omitempty"`
	KeyPath           string `json:"key_path,omitempty"`
	DefaultCWD        string `json:"default_cwd,omitempty"`
	ConnectTimeoutSec int    `json:"connect_timeout_sec,omitempty"`
	AllowSudo         bool   `json:"-"`
	InsecureHostKey   bool   `json:"insecure_host_key,omitempty"`
}

// ActiveExec describes an in-flight command execution (local, elevated, batch, or SSH).
type ActiveExec struct {
	ID        string    `json:"id"`
	Target    string    `json:"target"`
	Command   string    `json:"command"`
	Dir       string    `json:"dir,omitempty"`
	Elevated  bool      `json:"elevated,omitempty"`
	Remote    bool      `json:"remote,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// CancelFilter selects which in-flight executions to cancel.
type CancelFilter struct {
	ID           string
	Target       string
	ElevatedOnly bool
}

// SessionSnapshot describes a human WebUI interactive terminal tab (local PTY or SSH PTY).
type SessionSnapshot struct {
	ID        string    `json:"id"`
	Name      string    `json:"name,omitempty"`
	Kind      string    `json:"kind"` // pty | pipe | ssh
	Profile   string    `json:"profile,omitempty"`
	Command   string    `json:"command"`
	Host      string    `json:"host,omitempty"`
	CWD       string    `json:"cwd,omitempty"`
	Status    string    `json:"status"` // running | exited | stopped
	Cols      int       `json:"cols,omitempty"`
	Rows      int       `json:"rows,omitempty"`
	Seq       uint64    `json:"seq"`
	Elevated  bool      `json:"elevated,omitempty"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type ringBuffer struct {
	mu         sync.Mutex
	buf        []byte
	head       int
	size       int
	capBytes   int
	baseOffset uint64
	totalBytes atomic.Uint64
}

func (r *ringBuffer) limit() int {
	if r.capBytes > 0 {
		return r.capBytes
	}
	return maxLogBytes
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	lim := r.limit()
	newTotal := r.totalBytes.Add(uint64(len(p)))
	if len(p) >= lim {
		if len(r.buf) != lim {
			r.buf = make([]byte, lim)
		}
		copy(r.buf, p[len(p)-lim:])
		r.head = 0
		r.size = lim
		r.baseOffset = newTotal - uint64(lim)
		r.mu.Unlock()
		return len(p), nil
	}
	r.writeSmallLocked(p, lim)
	r.mu.Unlock()
	return len(p), nil
}

func (r *ringBuffer) writeSmallLocked(p []byte, lim int) {
	if len(r.buf) < lim && r.head == 0 && r.size+len(p) <= lim {
		r.buf = append(r.buf, p...)
		r.size = len(r.buf)
		return
	}
	if len(r.buf) < lim {
		next := make([]byte, lim)
		r.copyRangeLocked(next, 0, r.size)
		r.buf = next
		r.head = 0
	}
	tail := (r.head + r.size) % lim
	n1 := copy(r.buf[tail:], p)
	if n1 < len(p) {
		copy(r.buf, p[n1:])
	}
	if r.size+len(p) > lim {
		drop := r.size + len(p) - lim
		r.head = (r.head + drop) % lim
		r.size = lim
		r.baseOffset += uint64(drop)
		return
	}
	r.size += len(p)
}

func (r *ringBuffer) copyRangeLocked(dst []byte, start, count int) {
	if count <= 0 || len(r.buf) == 0 {
		return
	}
	lim := len(r.buf)
	pos := (r.head + start) % lim
	n1 := copy(dst[:count], r.buf[pos:])
	if n1 < count {
		copy(dst[n1:count], r.buf)
	}
}

func (r *ringBuffer) TotalBytes() uint64 {
	return r.totalBytes.Load()
}

func (r *ringBuffer) Tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := min(n, r.size)
	if count <= 0 {
		return ""
	}
	out := make([]byte, count)
	r.copyRangeLocked(out, r.size-count, count)
	return string(out)
}

func (r *ringBuffer) Snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 {
		return nil
	}
	out := make([]byte, r.size)
	r.copyRangeLocked(out, 0, r.size)
	return out
}

type sessionEntry struct {
	mu        sync.Mutex
	id        string
	name      string
	kind      string
	profile   string
	command   string
	host      string
	cwd       string
	status    string
	cols      int
	rows      int
	elevated  bool
	exitCode  *int
	startedAt time.Time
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

type activeExecEntry struct {
	meta   ActiveExec
	cancel context.CancelFunc
}

type Manager struct {
	mu             sync.RWMutex
	sessions       map[string]*sessionEntry
	activeExecs    map[string]*activeExecEntry
	runPrefix      string
	seq            atomic.Uint64
	execSeq        atomic.Uint64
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
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		pid := os.Getpid()
		b[0], b[1] = byte(pid>>8), byte(pid)
	}
	return &Manager{
		sessions:    make(map[string]*sessionEntry),
		activeExecs: make(map[string]*activeExecEntry),
		runPrefix:   hex.EncodeToString(b[:]),
		onChange:    onChange,
		pool:        newSSHPool(),
	}
}

func (m *Manager) nextSessionID(prefix string) string {
	return fmt.Sprintf("%s-%s-%d", prefix, m.runPrefix, m.seq.Add(1))
}

func (m *Manager) nextExecID() string {
	return fmt.Sprintf("run-%s-%d", m.runPrefix, m.execSeq.Add(1))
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
	switch action {
	case "run":
		return m.executeRun(ctx, p, defaultDir)
	case "list":
		return formatActiveExecListJSON(m.ListActiveExecs()), nil
	case "cancel", "kill":
		return m.executeCancelAction(p, false)
	case "kill_elevated":
		return m.executeCancelAction(p, true)
	default:
		return "", fmt.Errorf("unknown exec action %q (use run, list, cancel, or kill_elevated)", action)
	}
}

func (m *Manager) executeRun(ctx context.Context, p ExecParams, defaultDir string) (string, error) {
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
		return m.runSSHPooled(ctx, resolved)
	}
	return m.runOnce(ctx, p, defaultDir)
}

func (m *Manager) executeCancelAction(p ExecParams, elevatedOnly bool) (string, error) {
	if id := strings.TrimSpace(p.ID); id != "" {
		if err := m.CancelExec(id); err != nil {
			return "", err
		}
		b, _ := json.Marshal(map[string]any{"ok": true, "cancelled": 1, "ids": []string{id}})
		return string(b), nil
	}
	target := strings.TrimSpace(p.Profile)
	if target == "" && IsRemoteTarget(p.Target) {
		target = strings.TrimSpace(p.Target)
	}
	if target == "" {
		target = strings.TrimSpace(p.Host)
	}
	ids := m.CancelExecs(CancelFilter{
		Target:       target,
		ElevatedOnly: elevatedOnly || p.Elevated,
	})
	if elevatedOnly {
		_ = m.killElevatedTerminals()
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "cancelled": len(ids), "stopped": len(ids), "ids": ids})
	return string(b), nil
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

	execID := m.registerActiveExec(ActiveExec{
		Target: "local", Command: p.Cmd, Dir: dir, Elevated: p.Elevated, Remote: false,
	}, cancel)
	defer m.unregisterActiveExec(execID)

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
	} else if cctx.Err() == context.Canceled && ctx.Err() == nil {
		return "", fmt.Errorf("command cancelled (%s): %w", execID, context.Canceled)
	}
	if txt == "" {
		txt = "(no output)"
	}
	return fmt.Sprintf("Exit code: %d\n\n%s", code, txt), nil
}

// StartWebSession starts an interactive local PTY or SSH profile shell for the WebUI terminal.
func (m *Manager) StartWebSession(ctx context.Context, target, profileName, dir string, cols, rows int) (SessionSnapshot, error) {
	defShell, defCols, defRows, _, _ := m.terminalDefaults()
	cols, rows = clampTermSizeWithDefault(cols, rows, defCols, defRows)
	if strings.EqualFold(target, "ssh") || profileName != "" {
		p, err := m.resolveSSHParams(ExecParams{Profile: profileName})
		if err != nil {
			return SessionSnapshot{}, err
		}
		if p.Host == "" {
			return SessionSnapshot{}, errors.New("SSH profile is required")
		}
		se, _, err := m.dialAndStartSSHShell(ctx, p, cols, rows)
		if err != nil {
			return SessionSnapshot{}, err
		}
		return se.snapshot(), nil
	}
	command := defaultInteractiveShell(defShell)
	snap, err := m.startPTYSession(command, dir, cols, rows)
	if err == nil {
		return snap, nil
	}
	return m.startPipeSession(command, dir)
}

func (m *Manager) startPTYSession(command, dir string, cols, rows int) (SessionSnapshot, error) {
	pt, err := pty.New()
	if err != nil {
		return SessionSnapshot{}, err
	}
	cols, rows = clampTermSize(cols, rows)
	_ = pt.Resize(cols, rows)
	shell, args := shellArgs(command)
	cmd := pt.Command(shell, args...)
	cmd.Dir = dir
	cmd.Env = append(sanitizedEnv(), "TERM=xterm-256color")
	if err := cmd.Start(); err != nil {
		_ = pt.Close()
		return SessionSnapshot{}, err
	}

	var closePtyOnce sync.Once
	closePty := func() { closePtyOnce.Do(func() { _ = pt.Close() }) }

	_, _, _, ringCap, _ := m.terminalDefaults()
	se := &sessionEntry{
		id:        m.nextSessionID("term"),
		kind:      "pty",
		command:   command,
		cwd:       dir,
		status:    "running",
		cols:      cols,
		rows:      rows,
		startedAt: time.Now(),
		log:       ringBuffer{capBytes: ringCap},
		stdin:     pt,
		resizer:   func(c, r int) error { return pt.Resize(c, r) },
		signaler:  func(sig string) error { return sendOSProcessSignal(cmd.Process, sig) },
		closer: func() {
			closePty()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		},
	}
	m.registerSession(se)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(se, pt)
	}()
	go func() {
		err := cmd.Wait()
		select {
		case <-readDone:
		case <-time.After(150 * time.Millisecond):
		}
		closePty()
		m.finishSession(se, extractExitCode(err))
	}()
	return se.snapshot(), nil
}

func (m *Manager) startPipeSession(command, dir string) (SessionSnapshot, error) {
	cmd := shellCommand(context.Background(), command, dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return SessionSnapshot{}, err
	}
	_, _, _, ringCap, _ := m.terminalDefaults()
	se := &sessionEntry{
		id:        m.nextSessionID("term"),
		kind:      "pipe",
		command:   command,
		cwd:       dir,
		status:    "running",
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
		return SessionSnapshot{}, err
	}
	m.registerSession(se)
	go func() {
		err := cmd.Wait()
		m.finishSession(se, extractExitCode(err))
	}()
	return se.snapshot(), nil
}

// SubscribeSession replays buffered output and opens a live output stream for a WebUI terminal tab.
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

// WriteInput forwards raw terminal keystrokes into a running WebUI session without delay.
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
	c, r := clampTermSize(cols, rows)
	se.mu.Lock()
	se.cols, se.rows = c, r
	se.mu.Unlock()
	if se.resizer == nil {
		return nil
	}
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

// Kill stops a WebUI terminal session cleanly.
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

// RemoveSession deletes an exited/stopped WebUI terminal tab from memory (killing it first if still running).
func (m *Manager) RemoveSession(id string) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	if se.closer != nil {
		se.closer()
	}
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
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
	_ = m.CancelExecs(CancelFilter{})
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
		s.mu.Lock()
		if s.status == "running" {
			s.status = "stopped"
		}
		s.mu.Unlock()
	}
	if m.pool != nil {
		m.pool.closeAll()
	}
}

// Count returns the number of tracked WebUI terminal sessions without cloning or sorting.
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

func (se *sessionEntry) snapshot() SessionSnapshot {
	se.mu.Lock()
	defer se.mu.Unlock()
	return SessionSnapshot{
		ID:        se.id,
		Name:      se.name,
		Kind:      se.kind,
		Profile:   se.profile,
		Command:   se.command,
		Host:      se.host,
		CWD:       se.cwd,
		Status:    se.status,
		Cols:      se.cols,
		Rows:      se.rows,
		Seq:       se.log.TotalBytes(),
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
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		return sh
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
