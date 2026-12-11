package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"cleanrelay/internal/safety"
)

type PermissionMode string

const (
	ModeYOLO       PermissionMode = "yolo"
	ModePermission PermissionMode = "permission"
	ModeReadOnly   PermissionMode = "readonly"
)

const (
	defaultCacheMB             = 64
	defaultMaxConcurrency      = 8
	defaultMaxFileSizeBytes    = int64(10 * 1024 * 1024)
	defaultMaxOutputChars      = 40_000
	defaultMaxBatchSteps       = 32
	defaultApprovalTimeoutSec  = 120
	defaultCmdTimeoutSec       = 120
	defaultMaxCmdTimeoutSec    = 600
	defaultTerminalRingBytes   = 512 * 1024
	defaultMaxTerminals        = 32
	defaultHistoryMaxEntries   = 50_000
	defaultHistoryRetentionDay = 90
	defaultHistoryMaxOutBytes  = 256 * 1024
	defaultTermCols            = 120
	defaultTermRows            = 36
	defaultLogMaxEntries       = 2000
	maxRecentProjects          = 10
	tokenRandomBytes           = 24
)

// IndexedPath configures one local or remote root indexed and/or watched by WorkspaceCache.
type IndexedPath struct {
	Path         string   `json:"path"`
	Enabled      bool     `json:"enabled"`
	Watch        bool     `json:"watch"`
	ExcludeGlobs []string `json:"exclude_globs,omitempty"`
	MaxDepth     int      `json:"max_depth,omitempty"`
}

// HistoryConfig controls persistent SQLite WAL + FTS5 execution history.
type HistoryConfig struct {
	Enabled             bool   `json:"enabled"`
	DBPath              string `json:"db_path,omitempty"`
	MaxEntries          int    `json:"max_entries"`
	RetentionDays       int    `json:"retention_days"`
	MaxOutputStoreBytes int    `json:"max_output_store_bytes"`
	RedactSecrets       bool   `json:"redact_secrets"`
}

// TerminalConfig controls interactive PTY defaults and transcript capture.
type TerminalConfig struct {
	DefaultShell      string `json:"default_shell,omitempty"`
	DefaultCols       int    `json:"default_cols"`
	DefaultRows       int    `json:"default_rows"`
	RingBytes         int    `json:"ring_bytes"`
	MaxTerminals      int    `json:"max_terminals"`
	RecordTranscripts bool   `json:"record_transcripts"`
}

// MCPBehaviorConfig controls session bootstrap and timestamp ack behavior.
type MCPBehaviorConfig struct {
	IncludeTimestampAck bool     `json:"include_timestamp_ack"`
	AutoInjectBootstrap bool     `json:"auto_inject_bootstrap"`
	IncludeSystemInfo   bool     `json:"include_system_info"`
	IncludeSSHRoster    bool     `json:"include_ssh_roster"`
	AutoDiscoverFiles   bool     `json:"auto_discover_files"`
	AutoDiscoverNames   []string `json:"auto_discover_names,omitempty"`
}

type Settings struct {
	Mode                   PermissionMode    `json:"mode"`
	ProjectRoot            string            `json:"project_root"`
	RecentProjects         []string          `json:"recent_projects"`
	FolderJail             bool              `json:"folder_jail"`
	ProtectDataDir         bool              `json:"protect_data_dir"`
	BlockAdminOnTunnels    bool              `json:"block_admin_on_tunnels"`
	AllowSudo              bool              `json:"allow_sudo"`
	SudoCommand            string            `json:"sudo_command,omitempty"`
	ExtraAllowedHosts      []string          `json:"extra_allowed_hosts,omitempty"`
	RedactionPatterns      []string          `json:"redaction_patterns,omitempty"`
	CacheMB                int               `json:"cache_mb"`
	IndexedPaths           []IndexedPath     `json:"indexed_paths,omitempty"`
	MaxConcurrency         int               `json:"max_concurrency"`
	MaxFileSizeBytes       int64             `json:"max_file_size_bytes"`
	MaxOutputChars         int               `json:"max_output_chars"`
	MaxBatchSteps          int               `json:"max_batch_steps"`
	ApprovalTimeoutSec     int               `json:"approval_timeout_sec"`
	DefaultCmdTimeoutSec   int               `json:"default_cmd_timeout_sec"`
	MaxCmdTimeoutSec       int               `json:"max_cmd_timeout_sec"`
	LogLevel               string            `json:"log_level"`
	LogMaxEntries          int               `json:"log_max_entries"`
	CFToken                string            `json:"cf_token,omitempty"`
	CFBin                  string            `json:"cf_bin,omitempty"`
	Safety                 safety.Policy     `json:"safety"`
	History                HistoryConfig     `json:"history"`
	Terminal               TerminalConfig    `json:"terminal"`
	MCP                    MCPBehaviorConfig `json:"mcp"`
	SSHProfiles            []SSHProfile      `json:"ssh_profiles,omitempty"`
	SystemInstructionsFile string            `json:"system_instructions_file,omitempty"`
	SystemInstructionsText string            `json:"system_instructions_text,omitempty"`
}

type LoadOptions struct {
	ConfigPath             string
	DataDir                string
	ProjectDir             string
	ModeOverride           string
	TokenOverride          string
	RotateToken            bool
	FolderJail             *bool
	AllowSudo              *bool
	CacheMB                int
	MaxConcurrency         int
	MaxOutChars            int
	LogLevel               string
	CFToken                string
	CFBin                  string
	SystemInstructionsFile string
	SystemInstructionsText string
}

type Store struct {
	mu         sync.RWMutex
	homeDir    string
	realHome   string
	cfgFile    string
	tokFile    string
	iniFile    string
	iniToken   string
	iniRuntime RuntimeFlags
	token      string
	settings   Settings
	onChange   func(Settings)
	version    atomic.Uint64
	instrMu    sync.Mutex
	instrCache instrCacheEntry
}

// ParseMode normalizes mode aliases (auto->yolo, perma->permission).
func ParseMode(raw string) (PermissionMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "auto":
		return ModeYOLO, nil
	case "permission", "perma":
		return ModePermission, nil
	case "readonly", "ro":
		return ModeReadOnly, nil
	default:
		return "", fmt.Errorf("invalid mode %q (use yolo, permission, or readonly)", raw)
	}
}

func ValidLogLevel(lvl string) bool {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "trace", "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}

func defaultSettings() Settings {
	return Settings{
		Mode:                 ModeYOLO,
		FolderJail:           false,
		ProtectDataDir:       true,
		BlockAdminOnTunnels:  true,
		AllowSudo:            false,
		SudoCommand:          "sudo -n",
		CacheMB:              defaultCacheMB,
		MaxConcurrency:       defaultMaxConcurrency,
		MaxFileSizeBytes:     defaultMaxFileSizeBytes,
		MaxOutputChars:       defaultMaxOutputChars,
		MaxBatchSteps:        defaultMaxBatchSteps,
		ApprovalTimeoutSec:   defaultApprovalTimeoutSec,
		DefaultCmdTimeoutSec: defaultCmdTimeoutSec,
		MaxCmdTimeoutSec:     defaultMaxCmdTimeoutSec,
		LogLevel:             "info",
		LogMaxEntries:        defaultLogMaxEntries,
		Safety:               safety.DefaultPolicy(),
		History: HistoryConfig{
			Enabled:             true,
			MaxEntries:          defaultHistoryMaxEntries,
			RetentionDays:       defaultHistoryRetentionDay,
			MaxOutputStoreBytes: defaultHistoryMaxOutBytes,
			RedactSecrets:       true,
		},
		Terminal: TerminalConfig{
			DefaultCols:       defaultTermCols,
			DefaultRows:       defaultTermRows,
			RingBytes:         defaultTerminalRingBytes,
			MaxTerminals:      defaultMaxTerminals,
			RecordTranscripts: true,
		},
		MCP: MCPBehaviorConfig{
			IncludeTimestampAck: true,
			AutoInjectBootstrap: true,
			IncludeSystemInfo:   true,
			IncludeSSHRoster:    true,
			AutoDiscoverFiles:   true,
			AutoDiscoverNames:   []string{"AGENTS.md", "GEMINI.md", "CLAUDE.md", ".cursorrules"},
		},
	}
}

func defaultHomeDir(override string) (string, error) {
	if d := strings.TrimSpace(override); d != "" {
		return filepath.Abs(expandHome(d))
	}
	for _, env := range []string{"CLEANRELAY_DATA_DIR", "CLEANRELAY_HOME", "WEB2PC_HOME"} {
		if val := strings.TrimSpace(os.Getenv(env)); val != "" {
			return filepath.Abs(expandHome(val))
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cleanrelay"), nil
}

func Load(opts LoadOptions) (*Store, error) {
	homeDir, err := defaultHomeDir(opts.DataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, err
	}
	realHome := homeDir
	if resolved, rErr := filepath.EvalSymlinks(homeDir); rErr == nil {
		realHome = resolved
	}
	s := &Store{
		homeDir:  homeDir,
		realHome: realHome,
		cfgFile:  filepath.Join(homeDir, "config.json"),
		tokFile:  filepath.Join(homeDir, "token"),
		settings: defaultSettings(),
	}
	s.loadPersisted()
	if err := s.applyINIAndOverrides(opts, homeDir); err != nil {
		return nil, err
	}
	target := opts.ProjectDir
	if target == "" {
		target = s.settings.ProjectRoot
	}
	if target == "" {
		target = "."
	}
	if err := s.SetProject(target); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) applyINIAndOverrides(opts LoadOptions, homeDir string) error {
	if iniPath, found, err := resolveConfigINIPath(opts.ConfigPath, homeDir); err != nil {
		return err
	} else if found {
		s.iniFile = iniPath
		if err := s.loadINIFile(iniPath); err != nil {
			return err
		}
	}
	if err := s.applyOverrides(opts); err != nil {
		return err
	}
	tokOverride := opts.TokenOverride
	if tokOverride == "" {
		tokOverride = s.iniToken
	}
	return s.initToken(opts.RotateToken, tokOverride)
}

func (s *Store) loadPersisted() {
	raw, err := os.ReadFile(s.cfgFile)
	if err != nil {
		return
	}
	var loaded Settings
	if json.Unmarshal(raw, &loaded) != nil {
		return
	}
	if m, err := ParseMode(string(loaded.Mode)); err == nil {
		s.settings.Mode = m
	}
	if loaded.ProjectRoot != "" {
		s.settings.ProjectRoot = loaded.ProjectRoot
	}
	if len(loaded.RecentProjects) > 0 {
		s.settings.RecentProjects = loaded.RecentProjects
	}
	s.settings.FolderJail = loaded.FolderJail
	s.settings.AllowSudo = loaded.AllowSudo
	s.applyPersistedSections(raw, loaded)
	s.applyPersistedLimits(loaded)
}

func (s *Store) applyPersistedSections(raw []byte, loaded Settings) {
	var keyMap map[string]json.RawMessage
	if json.Unmarshal(raw, &keyMap) != nil {
		return
	}
	s.applyPersistedSectionFlags(keyMap, loaded)
	if loaded.SudoCommand != "" {
		s.settings.SudoCommand = loaded.SudoCommand
	}
	if len(loaded.ExtraAllowedHosts) > 0 {
		s.settings.ExtraAllowedHosts = loaded.ExtraAllowedHosts
	}
	if len(loaded.RedactionPatterns) > 0 {
		s.settings.RedactionPatterns = loaded.RedactionPatterns
	}
}

func (s *Store) applyPersistedSectionFlags(keyMap map[string]json.RawMessage, loaded Settings) {
	if _, ok := keyMap["safety"]; ok {
		s.settings.Safety = loaded.Safety
	}
	if _, ok := keyMap["protect_data_dir"]; ok {
		s.settings.ProtectDataDir = loaded.ProtectDataDir
	}
	if _, ok := keyMap["block_admin_on_tunnels"]; ok {
		s.settings.BlockAdminOnTunnels = loaded.BlockAdminOnTunnels
	}
	if _, ok := keyMap["history"]; ok {
		s.settings.History = loaded.History
	}
	if _, ok := keyMap["terminal"]; ok {
		s.settings.Terminal = loaded.Terminal
	}
	if _, ok := keyMap["mcp"]; ok {
		s.settings.MCP = loaded.MCP
	}
}

func (s *Store) applyPersistedLimits(loaded Settings) {
	applyPositiveInt(&s.settings.CacheMB, loaded.CacheMB)
	applyPositiveInt(&s.settings.MaxOutputChars, loaded.MaxOutputChars)
	applyPositiveInt(&s.settings.ApprovalTimeoutSec, loaded.ApprovalTimeoutSec)
	applyPositiveInt(&s.settings.DefaultCmdTimeoutSec, loaded.DefaultCmdTimeoutSec)
	applyPositiveInt(&s.settings.MaxCmdTimeoutSec, loaded.MaxCmdTimeoutSec)
	if loaded.MaxConcurrency > 0 {
		s.settings.MaxConcurrency = max(1, min(loaded.MaxConcurrency, 64))
	}
	if loaded.MaxFileSizeBytes > 0 {
		s.settings.MaxFileSizeBytes = loaded.MaxFileSizeBytes
	}
	if loaded.MaxBatchSteps > 0 {
		s.settings.MaxBatchSteps = max(1, min(loaded.MaxBatchSteps, 256))
	}
	if ValidLogLevel(loaded.LogLevel) {
		s.settings.LogLevel = strings.ToLower(loaded.LogLevel)
	}
	if loaded.LogMaxEntries > 0 {
		s.settings.LogMaxEntries = max(200, min(loaded.LogMaxEntries, 20000))
	}
	s.settings.CFToken = loaded.CFToken
	s.settings.CFBin = loaded.CFBin
	if len(loaded.SSHProfiles) > 0 {
		s.settings.SSHProfiles = normalizePersistedProfiles(loaded.SSHProfiles)
	}
	s.settings.SystemInstructionsFile = strings.TrimSpace(loaded.SystemInstructionsFile)
	s.settings.SystemInstructionsText = loaded.SystemInstructionsText
}

func applyPositiveInt(dst *int, val int) {
	if val > 0 {
		*dst = val
	}
}

func (s *Store) applyOverrides(opts LoadOptions) error {
	if opts.ModeOverride != "" {
		m, err := ParseMode(opts.ModeOverride)
		if err != nil {
			return err
		}
		s.settings.Mode = m
	}
	if opts.FolderJail != nil {
		s.settings.FolderJail = *opts.FolderJail
	}
	if opts.AllowSudo != nil {
		s.settings.AllowSudo = *opts.AllowSudo
	}
	if opts.CacheMB > 0 {
		s.settings.CacheMB = opts.CacheMB
	}
	if opts.MaxConcurrency > 0 {
		s.settings.MaxConcurrency = max(1, min(opts.MaxConcurrency, 64))
	}
	if opts.MaxOutChars > 0 {
		s.settings.MaxOutputChars = opts.MaxOutChars
	}
	if opts.LogLevel != "" {
		if !ValidLogLevel(opts.LogLevel) {
			return fmt.Errorf("invalid log level %q", opts.LogLevel)
		}
		s.settings.LogLevel = strings.ToLower(opts.LogLevel)
	}
	s.applyTunnelOverrides(opts)
	return nil
}

func (s *Store) applyTunnelOverrides(opts LoadOptions) {
	if opts.CFToken != "" {
		s.settings.CFToken = opts.CFToken
	}
	if opts.CFBin != "" {
		s.settings.CFBin = opts.CFBin
	}
	if opts.SystemInstructionsFile != "" {
		s.settings.SystemInstructionsFile = strings.TrimSpace(opts.SystemInstructionsFile)
	}
	if opts.SystemInstructionsText != "" {
		s.settings.SystemInstructionsText = opts.SystemInstructionsText
	}
}

func (s *Store) initToken(rotate bool, override string) error {
	if override != "" {
		s.token = override
		return nil
	}
	if !rotate {
		if raw, err := os.ReadFile(s.tokFile); err == nil {
			if tok := strings.TrimSpace(string(raw)); tok != "" {
				s.token = tok
				return nil
			}
		}
	}
	_, err := s.generateAndSaveTokenLocked()
	return err
}

func (s *Store) generateAndSaveTokenLocked() (string, error) {
	b := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	if err := writeAtomicFile(s.tokFile, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	s.token = tok
	return tok, nil
}

// RotateToken atomically generates and persists a new master bearer token.
func (s *Store) RotateToken() (string, error) {
	s.mu.Lock()
	tok, err := s.generateAndSaveTokenLocked()
	snap := s.snapshotLocked()
	fn := s.onChange
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	s.version.Add(1)
	if fn != nil {
		fn(snap)
	}
	return tok, nil
}

// Version returns a monotonic revision bumped whenever settings or tokens change.
func (s *Store) Version() uint64 { return s.version.Load() }

func (s *Store) HomeDir() string       { return s.homeDir }
func (s *Store) ConfigINIPath() string { return s.iniFile }
func (s *Store) INIRuntime() RuntimeFlags {
	s.mu.RLock()
	rt := s.iniRuntime
	s.mu.RUnlock()
	return rt
}

func (s *Store) Token() string {
	s.mu.RLock()
	tok := s.token
	s.mu.RUnlock()
	return tok
}

// Secrets returns all active secret literals to feed into security.Redactor.
func (s *Store) Secrets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, 4+len(s.settings.RedactionPatterns)+len(s.settings.SSHProfiles)*2)
	if s.token != "" {
		out = append(out, s.token)
	}
	if s.settings.CFToken != "" {
		out = append(out, s.settings.CFToken)
	}
	for _, p := range s.settings.SSHProfiles {
		if p.Password != "" {
			out = append(out, p.Password)
		}
		if p.Passphrase != "" {
			out = append(out, p.Passphrase)
		}
	}
	out = append(out, s.settings.RedactionPatterns...)
	return out
}

func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// Mode returns the current permission mode without cloning Settings slices.
func (s *Store) Mode() PermissionMode {
	s.mu.RLock()
	m := s.settings.Mode
	s.mu.RUnlock()
	return m
}

// StatusSummary returns lightweight status fields under a single RLock with zero slice clones.
func (s *Store) StatusSummary() (mode PermissionMode, projectRoot string, folderJail, allowSudo bool, sshProfiles int) {
	s.mu.RLock()
	mode = s.settings.Mode
	projectRoot = s.settings.ProjectRoot
	folderJail = s.settings.FolderJail
	allowSudo = s.settings.AllowSudo
	sshProfiles = len(s.settings.SSHProfiles)
	s.mu.RUnlock()
	return mode, projectRoot, folderJail, allowSudo, sshProfiles
}

// FastLimits returns hot-path execution limits without cloning Settings slices.
func (s *Store) FastLimits() (PermissionMode, int, int, int) {
	s.mu.RLock()
	m := s.settings.Mode
	maxOut := s.settings.MaxOutputChars
	aprSec := s.settings.ApprovalTimeoutSec
	conc := s.settings.MaxConcurrency
	s.mu.RUnlock()
	return m, maxOut, aprSec, conc
}

// BlockAdminOnTunnels returns the setting without cloning Settings slices.
func (s *Store) BlockAdminOnTunnels() bool {
	s.mu.RLock()
	v := s.settings.BlockAdminOnTunnels
	s.mu.RUnlock()
	return v
}

// IsExtraAllowedHost checks extra_allowed_hosts without cloning Settings slices.
func (s *Store) IsExtraAllowedHost(host, bare string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, extra := range s.settings.ExtraAllowedHosts {
		if strings.EqualFold(host, extra) || strings.EqualFold(bare, extra) {
			return true
		}
	}
	return false
}

// ProjectRoot returns the current project root without cloning Settings slices.
func (s *Store) ProjectRoot() string {
	s.mu.RLock()
	root := s.settings.ProjectRoot
	s.mu.RUnlock()
	return root
}

// MaxFileSizeBytes returns the max file size limit without cloning Settings slices.
func (s *Store) MaxFileSizeBytes() int64 {
	s.mu.RLock()
	n := s.settings.MaxFileSizeBytes
	s.mu.RUnlock()
	return n
}

// MaxBatchSteps returns the configured maximum DAG batch step count.
func (s *Store) MaxBatchSteps() int {
	s.mu.RLock()
	n := s.settings.MaxBatchSteps
	s.mu.RUnlock()
	if n <= 0 {
		return defaultMaxBatchSteps
	}
	return n
}

// CmdTimeouts returns (defaultTimeoutSec, maxTimeoutSec).
func (s *Store) CmdTimeouts() (int, int) {
	s.mu.RLock()
	def, mx := s.settings.DefaultCmdTimeoutSec, s.settings.MaxCmdTimeoutSec
	s.mu.RUnlock()
	return def, mx
}

// TerminalConfig returns the active terminal defaults.
func (s *Store) TerminalConfig() TerminalConfig {
	s.mu.RLock()
	tc := s.settings.Terminal
	s.mu.RUnlock()
	return tc
}

// MCPFlags returns hot-path MCP response flags without cloning slices.
func (s *Store) MCPFlags() (includeTS, autoBootstrap, includeSys bool) {
	s.mu.RLock()
	includeTS = s.settings.MCP.IncludeTimestampAck
	autoBootstrap = s.settings.MCP.AutoInjectBootstrap
	includeSys = s.settings.MCP.IncludeSystemInfo
	s.mu.RUnlock()
	return includeTS, autoBootstrap, includeSys
}

// MCPConfig returns the active MCP bootstrap/context behavior settings.
func (s *Store) MCPConfig() MCPBehaviorConfig {
	s.mu.RLock()
	mc := s.settings.MCP
	mc.AutoDiscoverNames = slices.Clone(s.settings.MCP.AutoDiscoverNames)
	s.mu.RUnlock()
	return mc
}

// SetLogMaxEntries updates the diagnostic log ring buffer capacity (200-20000).
func (s *Store) SetLogMaxEntries(n int) error {
	if n < 200 || n > 20000 {
		return fmt.Errorf("log_max_entries must be between 200 and 20000")
	}
	s.mu.Lock()
	s.settings.LogMaxEntries = n
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func (s *Store) pathSettings() (string, bool, bool) {
	s.mu.RLock()
	root := s.settings.ProjectRoot
	jail := s.settings.FolderJail
	protect := s.settings.ProtectDataDir
	s.mu.RUnlock()
	return root, jail, protect
}

// Redacted returns a UI-safe Settings copy without exposing CFToken or SSH secrets.
func (s *Store) Redacted() Settings {
	cp := s.Get()
	if cp.CFToken != "" {
		cp.CFToken = "[configured]"
	}
	cp.SSHProfiles = redactProfiles(cp.SSHProfiles)
	return cp
}

func (s *Store) SetOnChange(fn func(Settings)) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Store) SetMode(mode PermissionMode) error {
	m, err := ParseMode(string(mode))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings.Mode = m
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func (s *Store) SetFolderJail(enabled bool) {
	s.mu.Lock()
	s.settings.FolderJail = enabled
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetAllowSudo(enabled bool) {
	s.mu.Lock()
	s.settings.AllowSudo = enabled
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetProtectDataDir(enabled bool) {
	s.mu.Lock()
	s.settings.ProtectDataDir = enabled
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetSafetyPolicy(p safety.Policy) {
	s.mu.Lock()
	s.settings.Safety = p
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetLogLevel(level string) error {
	if !ValidLogLevel(level) {
		return fmt.Errorf("invalid log level %q", level)
	}
	s.mu.Lock()
	s.settings.LogLevel = strings.ToLower(strings.TrimSpace(level))
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

// UpdateRuntimeLimits validates and updates live runtime tuning parameters.
func (s *Store) UpdateRuntimeLimits(approvalSec, maxConc, maxOut *int) error {
	if err := validateOptionalRange("approval_timeout_sec", approvalSec, 10, 3600); err != nil {
		return err
	}
	if err := validateOptionalRange("max_concurrency", maxConc, 1, 64); err != nil {
		return err
	}
	if err := validateOptionalRange("max_output_chars", maxOut, 4000, 500000); err != nil {
		return err
	}
	changed := false
	s.mu.Lock()
	if approvalSec != nil {
		s.settings.ApprovalTimeoutSec = *approvalSec
		changed = true
	}
	if maxConc != nil {
		s.settings.MaxConcurrency = *maxConc
		changed = true
	}
	if maxOut != nil {
		s.settings.MaxOutputChars = *maxOut
		changed = true
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if changed {
		s.persistAndNotify(snap)
	}
	return nil
}

func validateOptionalRange(name string, ptr *int, lo, hi int) error {
	if ptr != nil && (*ptr < lo || *ptr > hi) {
		return fmt.Errorf("%s must be between %d and %d", name, lo, hi)
	}
	return nil
}

func (s *Store) SetProject(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("project path cannot be empty")
	}
	trimmed = expandHome(trimmed)
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return err
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("project path %q: %w", path, err)
	}
	st, err := os.Stat(realPath)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", realPath)
	}
	s.mu.Lock()
	s.settings.ProjectRoot = realPath
	s.settings.RecentProjects = pushRecent(s.settings.RecentProjects, realPath)
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

// ResolvePath resolves raw against ProjectRoot, enforcing FolderJail and ProtectDataDir.
func (s *Store) ResolvePath(raw string) (string, bool, error) {
	p, _, outside, err := s.ResolvePathWithStat(raw)
	return p, outside, err
}

// ResolvePathWithStat resolves raw against ProjectRoot and returns any non-symlink os.FileInfo
// already obtained during canonicalization, avoiding a redundant stat syscall on hot reads.
func (s *Store) ResolvePathWithStat(raw string) (string, os.FileInfo, bool, error) {
	return s.resolvePathFromInternal("", raw)
}

// ResolvePathFrom resolves raw against baseDir (or ProjectRoot if blank),
// canonicalizing symlinks and enforcing FolderJail and ProtectDataDir.
func (s *Store) ResolvePathFrom(baseDir, raw string) (string, bool, error) {
	p, _, outside, err := s.resolvePathFromInternal(baseDir, raw)
	return p, outside, err
}

func (s *Store) resolvePathFromInternal(baseDir, raw string) (string, os.FileInfo, bool, error) {
	root, jail, protect := s.pathSettings()
	base := root
	if strings.TrimSpace(baseDir) != "" {
		base = baseDir
	}
	p := strings.TrimSpace(raw)
	if p == "" {
		p = "."
	}
	p = expandHome(p)
	resolved, st, err := resolveCanonicalPath(root, base, p)
	if err != nil {
		return "", nil, false, err
	}
	if protect && s.isProtectedDataPath(resolved) {
		return "", nil, true, fmt.Errorf("access denied: %s is inside protected data directory", raw)
	}
	outside := !isWithinRoot(root, resolved)
	if jail && outside {
		return "", nil, true, fmt.Errorf("access denied: %s escapes project jail %s", raw, root)
	}
	return resolved, st, outside, nil
}

func resolveCanonicalPath(root, base, p string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(p) {
		if base == root && root != "" {
			if fast, st, ok := tryFastResolveUnderRoot(root, p); ok {
				return fast, st, nil
			}
		}
		p = filepath.Join(base, p)
	}
	var abs string
	if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		var err error
		abs, err = filepath.Abs(p)
		if err != nil {
			return "", nil, err
		}
	}
	res, err := resolveWithMissingTail(abs)
	return res, nil, err
}

// tryFastResolveUnderRoot resolves a clean relative path under an already-canonicalized
// project root by lstat-ing only the components below root using zero-alloc subslices.
// Falls back to full EvalSymlinks if any component is a symlink, missing, or traverses upward.
func tryFastResolveUnderRoot(root, rel string) (string, os.FileInfo, bool) {
	if rel == "." {
		return root, nil, true
	}
	clean := cleanRelativeFast(rel)
	if clean == "." {
		return root, nil, true
	}
	if isUpwardOrAbs(clean) {
		return "", nil, false
	}
	full := root + string(filepath.Separator) + clean
	st, ok := lstatNoSymlinkChain(full, len(root)+1, clean)
	if !ok {
		return "", nil, false
	}
	return full, st, true
}

func isUpwardOrAbs(clean string) bool {
	return clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean)
}

func lstatNoSymlinkChain(full string, baseLen int, clean string) (os.FileInfo, bool) {
	for i := 0; i < len(clean); i++ {
		if clean[i] != filepath.Separator {
			continue
		}
		st, err := os.Lstat(full[:baseLen+i])
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return nil, false
		}
	}
	st, err := os.Lstat(full)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	return st, true
}

func cleanRelativeFast(rel string) string {
	if strings.IndexByte(rel, filepath.Separator) < 0 && rel != ".." && rel != "." {
		return rel
	}
	return filepath.Clean(rel)
}

func (s *Store) isProtectedDataPath(resolved string) bool {
	return isWithinRoot(s.homeDir, resolved) || (s.realHome != "" && isWithinRoot(s.realHome, resolved))
}

func (s *Store) AssertWritable(resolved string) error {
	root, jail, protect := s.pathSettings()
	if jail && !isWithinRoot(root, resolved) {
		return fmt.Errorf("write denied: %s escapes project jail", resolved)
	}
	if protect && s.isProtectedDataPath(resolved) {
		return errors.New("write denied: cannot modify protected cleanRelay data directory")
	}
	return nil
}

func (s *Store) RelOf(resolved string) string {
	root := s.ProjectRoot()
	if root != "" && strings.HasPrefix(resolved, root) {
		if len(resolved) == len(root) {
			return "."
		}
		if resolved[len(root)] == filepath.Separator {
			rel := resolved[len(root)+1:]
			if filepath.Separator == '/' {
				return rel
			}
			return filepath.ToSlash(rel)
		}
	}
	rel, err := filepath.Rel(root, resolved)
	if err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(resolved)
}

func (s *Store) snapshotLocked() Settings {
	cp := s.settings
	cp.RecentProjects = slices.Clone(s.settings.RecentProjects)
	cp.SSHProfiles = slices.Clone(s.settings.SSHProfiles)
	cp.ExtraAllowedHosts = slices.Clone(s.settings.ExtraAllowedHosts)
	cp.RedactionPatterns = slices.Clone(s.settings.RedactionPatterns)
	cp.MCP.AutoDiscoverNames = slices.Clone(s.settings.MCP.AutoDiscoverNames)
	return cp
}

func (s *Store) persistAndNotify(snap Settings) {
	s.version.Add(1)
	if b, err := json.MarshalIndent(snap, "", "  "); err == nil {
		_ = writeAtomicFile(s.cfgFile, append(b, '\n'), 0o600)
	}
	s.mu.RLock()
	fn := s.onChange
	s.mu.RUnlock()
	if fn != nil {
		fn(snap)
	}
}

func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, "~\\") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

func resolveWithMissingTail(abs string) (string, error) {
	cur := abs
	var tail []string
	for {
		realPath, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realPath = filepath.Join(realPath, tail[i])
			}
			return filepath.Clean(realPath), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinRoot(root, target string) bool {
	if root == "" {
		return false
	}
	if target == root || hasDirPrefix(root, target) {
		return true
	}
	if isUnixAbsPair(root, target) {
		return root == "/"
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func hasDirPrefix(root, target string) bool {
	return len(target) > len(root) && target[len(root)] == filepath.Separator && strings.HasPrefix(target, root)
}

func isUnixAbsPair(a, b string) bool {
	return filepath.Separator == '/' && len(a) > 0 && a[0] == '/' && len(b) > 0 && b[0] == '/'
}

func pushRecent(list []string, item string) []string {
	out := []string{item}
	for _, p := range list {
		if p != item {
			out = append(out, p)
		}
		if len(out) >= maxRecentProjects {
			break
		}
	}
	return out
}

func writeAtomicFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cleanrelay-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}
