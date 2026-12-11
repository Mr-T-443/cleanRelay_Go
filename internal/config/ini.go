package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RuntimeFlags holds CLI-equivalent startup options configurable via config.ini.
type RuntimeFlags struct {
	Port       int
	RandomPort *bool
	Bind       string
	Hostname   string
	PublicURL  string
	LAN        *bool
	IPv4Only   *bool
	IPv6Only   *bool
	NoTunnel   *bool
	NoQR       *bool
	LogJSON    *bool
	LogFile    string
	Pprof      *bool
	Quiet      *bool
	NoOpen     *bool
	Stdio      *bool
}

type iniSectionMap map[string]map[string]string

func resolveConfigINIPath(explicit, homeDir string) (string, bool, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		resolved := expandHome(p)
		if _, err := os.Stat(resolved); err != nil {
			return "", false, fmt.Errorf("config file %q: %w", p, err)
		}
		return resolved, true, nil
	}
	for _, cand := range []string{"config.ini", filepath.Join(homeDir, "config.ini")} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true, nil
		}
	}
	return "", false, nil
}

func (s *Store) loadINIFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}
	sections, err := parseINI(string(raw))
	if err != nil {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	return s.applyINISections(sections)
}

func parseINI(src string) (iniSectionMap, error) {
	out := make(iniSectionMap, 8)
	section := ""
	var curMap map[string]string
	lineNo := 0
	for rest := src; ; {
		rawLine, next, hasMore := strings.Cut(rest, "\n")
		lineNo++
		line := stripINIComment(strings.TrimSpace(rawLine))
		if line != "" {
			if line[0] == '[' {
				hdr, err := parseINISectionHeader(line, lineNo)
				if err != nil {
					return nil, err
				}
				section = hdr
				curMap = ensureINISection(out, section)
			} else {
				key, val, err := parseINIKeyVal(line, lineNo)
				if err != nil {
					return nil, err
				}
				if curMap == nil {
					curMap = ensureINISection(out, section)
				}
				curMap[key] = val
			}
		}
		if !hasMore {
			break
		}
		rest = next
	}
	return out, nil
}

func ensureINISection(m iniSectionMap, section string) map[string]string {
	if kv, ok := m[section]; ok {
		return kv
	}
	kv := make(map[string]string, 8)
	m[section] = kv
	return kv
}

func parseINISectionHeader(line string, lineNo int) (string, error) {
	if !strings.HasSuffix(line, "]") {
		return "", fmt.Errorf("line %d: unclosed section header", lineNo)
	}
	section := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
	if section == "" {
		return "", fmt.Errorf("line %d: empty section header", lineNo)
	}
	return section, nil
}

func parseINIKeyVal(line string, lineNo int) (string, string, error) {
	k, v, ok := strings.Cut(line, "=")
	if !ok {
		return "", "", fmt.Errorf("line %d: expected key = value", lineNo)
	}
	key := strings.ToLower(strings.TrimSpace(k))
	if key == "" {
		return "", "", fmt.Errorf("line %d: empty key", lineNo)
	}
	return key, unquoteINIValue(strings.TrimSpace(v)), nil
}

func stripINIComment(line string) string {
	if !hasCommentMarker(line) {
		return line
	}
	if line[0] == '#' || line[0] == ';' {
		return ""
	}
	return stripINICommentQuoted(line)
}

func hasCommentMarker(line string) bool {
	return line != "" && (strings.IndexByte(line, '#') >= 0 || strings.IndexByte(line, ';') >= 0)
}

func stripINICommentQuoted(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inDouble {
			escaped = true
			continue
		}
		if updateQuoteState(c, &inSingle, &inDouble) {
			continue
		}
		if (c == '#' || c == ';') && !inSingle && !inDouble {
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

func updateQuoteState(c byte, inSingle, inDouble *bool) bool {
	if c == '"' && !*inSingle {
		*inDouble = !*inDouble
		return true
	}
	if c == '\'' && !*inDouble {
		*inSingle = !*inSingle
		return true
	}
	return false
}

func unquoteINIValue(v string) string {
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		inner := v[1 : len(v)-1]
		if v[0] == '"' && strings.IndexByte(inner, '\\') >= 0 {
			inner = strings.ReplaceAll(inner, `\n`, "\n")
			inner = strings.ReplaceAll(inner, `\"`, `"`)
		}
		return inner
	}
	if strings.IndexByte(v, '\\') >= 0 {
		return strings.ReplaceAll(v, `\n`, "\n")
	}
	return v
}

func (s *Store) applyINISections(sec iniSectionMap) error {
	steps := []func() error{
		func() error { return s.applyINIServer(sec["server"]) },
		func() error { return s.applyINILimits(sec["limits"]) },
		func() error { return s.applyINISecurity(sec["security"]) },
		func() error { return s.applyINIMCP(sec["mcp"]) },
		func() error { return s.applyINIHistory(sec["history"]) },
		func() error { return s.applyINITerminal(sec["terminal"]) },
		func() error { return s.applyINILogging(sec["logging"]) },
		func() error { return s.applyINISafety(sec["safety"]) },
		func() error { return s.applyINISSHProfiles(sec) },
	}
	for _, fn := range steps {
		if err := fn(); err != nil {
			return err
		}
	}
	s.applyINITunnel(sec["tunnel"])
	s.applyINIInstructions(sec["instructions"])
	return nil
}

func (s *Store) applyINIServer(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if v := kv["mode"]; v != "" {
		m, err := ParseMode(v)
		if err != nil {
			return err
		}
		s.settings.Mode = m
	}
	if v := kv["project_root"]; v != "" {
		s.settings.ProjectRoot = v
	}
	if v := kv["log_level"]; v != "" {
		if !ValidLogLevel(v) {
			return fmt.Errorf("invalid log_level %q", v)
		}
		s.settings.LogLevel = strings.ToLower(v)
	}
	return s.applyINIServerNumbers(kv)
}

func (s *Store) applyINIServerNumbers(kv map[string]string) error {
	if err := parseINIOptionalInt(kv["port"], &s.iniRuntime.Port); err != nil {
		return fmt.Errorf("server.port: %w", err)
	}
	if err := parseINIOptionalInt(kv["cache_mb"], &s.settings.CacheMB); err != nil {
		return fmt.Errorf("server.cache_mb: %w", err)
	}
	if err := parseINIOptionalInt(kv["max_concurrency"], &s.settings.MaxConcurrency); err != nil {
		return fmt.Errorf("server.max_concurrency: %w", err)
	}
	if err := parseINIOptionalInt64(kv["max_file_size_bytes"], &s.settings.MaxFileSizeBytes); err != nil {
		return fmt.Errorf("server.max_file_size_bytes: %w", err)
	}
	if err := parseINIOptionalInt(kv["max_output_chars"], &s.settings.MaxOutputChars); err != nil {
		return fmt.Errorf("server.max_output_chars: %w", err)
	}
	if err := parseINIOptionalInt(kv["approval_timeout_sec"], &s.settings.ApprovalTimeoutSec); err != nil {
		return fmt.Errorf("server.approval_timeout_sec: %w", err)
	}
	s.settings.MaxConcurrency = max(1, min(s.settings.MaxConcurrency, 64))
	s.iniRuntime.LogFile = kv["log_file"]
	s.iniRuntime.Bind = strings.TrimSpace(kv["bind"])
	s.iniRuntime.Hostname = strings.TrimSpace(kv["hostname"])
	s.iniRuntime.PublicURL = strings.TrimSpace(kv["public_url"])
	return applyINIRuntimeBools(kv, &s.iniRuntime)
}

func (s *Store) applyINILimits(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	ints := []struct {
		key string
		dst *int
	}{
		{"max_concurrency", &s.settings.MaxConcurrency},
		{"max_output_chars", &s.settings.MaxOutputChars},
		{"max_batch_steps", &s.settings.MaxBatchSteps},
		{"approval_timeout_sec", &s.settings.ApprovalTimeoutSec},
		{"default_cmd_timeout_sec", &s.settings.DefaultCmdTimeoutSec},
		{"max_cmd_timeout_sec", &s.settings.MaxCmdTimeoutSec},
		{"terminal_ring_bytes", &s.settings.Terminal.RingBytes},
		{"max_terminals", &s.settings.Terminal.MaxTerminals},
	}
	for _, p := range ints {
		if err := parseINIOptionalInt(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("limits.%s: %w", p.key, err)
		}
	}
	if err := parseINIOptionalInt64(kv["max_file_size_bytes"], &s.settings.MaxFileSizeBytes); err != nil {
		return fmt.Errorf("limits.max_file_size_bytes: %w", err)
	}
	s.settings.MaxConcurrency = max(1, min(s.settings.MaxConcurrency, 64))
	s.settings.MaxBatchSteps = max(1, min(s.settings.MaxBatchSteps, 256))
	return nil
}

func applyINIRuntimeBools(kv map[string]string, rt *RuntimeFlags) error {
	pairs := []struct {
		key string
		dst **bool
	}{
		{"random_port", &rt.RandomPort},
		{"lan", &rt.LAN},
		{"ipv4_only", &rt.IPv4Only},
		{"ipv6_only", &rt.IPv6Only},
		{"no_tunnel", &rt.NoTunnel},
		{"no_qr", &rt.NoQR},
		{"log_json", &rt.LogJSON},
		{"quiet", &rt.Quiet},
		{"no_open", &rt.NoOpen},
		{"stdio", &rt.Stdio},
	}
	for _, p := range pairs {
		if err := parseINIOptionalBoolPtr(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("server.%s: %w", p.key, err)
		}
	}
	return nil
}

func (s *Store) applyINISecurity(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	bools := []struct {
		key string
		dst *bool
	}{
		{"folder_jail", &s.settings.FolderJail},
		{"protect_data_dir", &s.settings.ProtectDataDir},
		{"block_admin_on_tunnels", &s.settings.BlockAdminOnTunnels},
		{"allow_sudo", &s.settings.AllowSudo},
	}
	for _, p := range bools {
		if err := parseINIOptionalBool(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("security.%s: %w", p.key, err)
		}
	}
	if cmd := strings.TrimSpace(kv["sudo_command"]); cmd != "" {
		s.settings.SudoCommand = cmd
	}
	if hosts := splitCSV(kv["extra_allowed_hosts"]); len(hosts) > 0 {
		s.settings.ExtraAllowedHosts = hosts
	}
	if pats := splitCSV(kv["redaction_patterns"]); len(pats) > 0 {
		s.settings.RedactionPatterns = pats
	}
	if tok := resolveINIEnv(kv["token"], kv["token_env"]); tok != "" {
		s.iniToken = tok
	}
	return nil
}

func (s *Store) applyINIMCP(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	bools := []struct {
		key string
		dst *bool
	}{
		{"include_timestamp_ack", &s.settings.MCP.IncludeTimestampAck},
		{"auto_inject_bootstrap", &s.settings.MCP.AutoInjectBootstrap},
		{"include_system_info", &s.settings.MCP.IncludeSystemInfo},
		{"include_ssh_roster", &s.settings.MCP.IncludeSSHRoster},
	}
	for _, p := range bools {
		if err := parseINIOptionalBool(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("mcp.%s: %w", p.key, err)
		}
	}
	return nil
}

func (s *Store) applyINIHistory(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if err := parseINIOptionalBool(kv["enabled"], &s.settings.History.Enabled); err != nil {
		return fmt.Errorf("history.enabled: %w", err)
	}
	if err := parseINIOptionalBool(kv["redact_secrets"], &s.settings.History.RedactSecrets); err != nil {
		return fmt.Errorf("history.redact_secrets: %w", err)
	}
	if p := strings.TrimSpace(kv["db_path"]); p != "" {
		s.settings.History.DBPath = expandHome(p)
	}
	if err := parseINIOptionalInt(kv["max_entries"], &s.settings.History.MaxEntries); err != nil {
		return fmt.Errorf("history.max_entries: %w", err)
	}
	if err := parseINIOptionalInt(kv["retention_days"], &s.settings.History.RetentionDays); err != nil {
		return fmt.Errorf("history.retention_days: %w", err)
	}
	if err := parseINIOptionalInt(kv["max_output_store_bytes"], &s.settings.History.MaxOutputStoreBytes); err != nil {
		return fmt.Errorf("history.max_output_store_bytes: %w", err)
	}
	return nil
}

func (s *Store) applyINITerminal(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if sh := strings.TrimSpace(kv["default_shell"]); sh != "" {
		s.settings.Terminal.DefaultShell = sh
	}
	if err := parseINIOptionalInt(kv["default_cols"], &s.settings.Terminal.DefaultCols); err != nil {
		return fmt.Errorf("terminal.default_cols: %w", err)
	}
	if err := parseINIOptionalInt(kv["default_rows"], &s.settings.Terminal.DefaultRows); err != nil {
		return fmt.Errorf("terminal.default_rows: %w", err)
	}
	if err := parseINIOptionalBool(kv["record_transcripts"], &s.settings.Terminal.RecordTranscripts); err != nil {
		return fmt.Errorf("terminal.record_transcripts: %w", err)
	}
	return nil
}

func (s *Store) applyINILogging(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if lvl := strings.TrimSpace(kv["level"]); lvl != "" {
		if !ValidLogLevel(lvl) {
			return fmt.Errorf("logging.level: invalid %q", lvl)
		}
		s.settings.LogLevel = strings.ToLower(lvl)
	}
	if err := parseINIOptionalBoolPtr(kv["json"], &s.iniRuntime.LogJSON); err != nil {
		return fmt.Errorf("logging.json: %w", err)
	}
	if f := strings.TrimSpace(kv["file"]); f != "" {
		s.iniRuntime.LogFile = expandHome(f)
	}
	if err := parseINIOptionalInt(kv["max_entries"], &s.settings.LogMaxEntries); err != nil {
		return fmt.Errorf("logging.max_entries: %w", err)
	}
	if s.settings.LogMaxEntries > 0 {
		s.settings.LogMaxEntries = max(200, min(s.settings.LogMaxEntries, 20000))
	}
	if err := parseINIOptionalBoolPtr(kv["pprof"], &s.iniRuntime.Pprof); err != nil {
		return fmt.Errorf("logging.pprof: %w", err)
	}
	return nil
}

func (s *Store) applyINITunnel(kv map[string]string) {
	if len(kv) == 0 {
		return
	}
	if tok := resolveINIEnv(kv["cf_token"], kv["cf_token_env"]); tok != "" {
		s.settings.CFToken = tok
	}
	if bin := kv["cf_bin"]; bin != "" {
		s.settings.CFBin = bin
	}
	_ = parseINIOptionalBoolPtr(kv["no_tunnel"], &s.iniRuntime.NoTunnel)
}

func (s *Store) applyINIInstructions(kv map[string]string) {
	if len(kv) == 0 {
		return
	}
	if f, ok := kv["file"]; ok {
		s.settings.SystemInstructionsFile = strings.TrimSpace(f)
	}
	if t, ok := kv["text"]; ok {
		s.settings.SystemInstructionsText = t
	}
	_ = parseINIOptionalBool(kv["auto_discover_files"], &s.settings.MCP.AutoDiscoverFiles)
	if names := splitCSV(kv["auto_discover_names"]); len(names) > 0 {
		s.settings.MCP.AutoDiscoverNames = names
	}
	_ = parseINIOptionalBool(kv["include_system_info"], &s.settings.MCP.IncludeSystemInfo)
	_ = parseINIOptionalBool(kv["include_ssh_roster"], &s.settings.MCP.IncludeSSHRoster)
}

func (s *Store) applyINISafety(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	pairs := []struct {
		key string
		dst *bool
	}{
		{"enabled", &s.settings.Safety.Enabled},
		{"block_destructive", &s.settings.Safety.BlockDestructive},
		{"block_system_paths", &s.settings.Safety.BlockSystemPaths},
		{"block_credentials", &s.settings.Safety.BlockCredentials},
		{"escalate_high_risk", &s.settings.Safety.EscalateHighRisk},
		{"strict_git", &s.settings.Safety.StrictGit},
	}
	for _, p := range pairs {
		if err := parseINIOptionalBool(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("safety.%s: %w", p.key, err)
		}
	}
	return nil
}

func (s *Store) applyINISSHProfiles(sec iniSectionMap) error {
	for name, kv := range sec {
		if !strings.HasPrefix(name, "ssh.") {
			continue
		}
		profName := strings.TrimSpace(strings.TrimPrefix(name, "ssh."))
		prof, err := buildINIProfile(profName, kv)
		if err != nil {
			return err
		}
		s.mergeINIProfile(prof)
	}
	return nil
}

func buildINIProfile(name string, kv map[string]string) (SSHProfile, error) {
	port := 22
	if err := parseINIOptionalInt(kv["port"], &port); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.port: %w", name, err)
	}
	timeoutSec := 0
	if err := parseINIOptionalInt(kv["connect_timeout_sec"], &timeoutSec); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.connect_timeout_sec: %w", name, err)
	}
	var insecure, allowSudo, cacheEnabled bool
	if err := parseINIOptionalBool(kv["insecure_host_key"], &insecure); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.insecure_host_key: %w", name, err)
	}
	if err := parseINIOptionalBool(kv["allow_sudo"], &allowSudo); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.allow_sudo: %w", name, err)
	}
	if err := parseINIOptionalBool(kv["cache_enabled"], &cacheEnabled); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.cache_enabled: %w", name, err)
	}
	cacheTTL := 0
	if err := parseINIOptionalInt(kv["cache_ttl_sec"], &cacheTTL); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.cache_ttl_sec: %w", name, err)
	}
	var idxPaths []IndexedPath
	for _, rp := range splitCSV(kv["indexed_paths"]) {
		idxPaths = append(idxPaths, IndexedPath{Path: rp, Enabled: true})
	}
	return validateProfileInput(SSHProfile{
		Name:              name,
		Host:              kv["host"],
		Port:              port,
		User:              kv["user"],
		KeyPath:           kv["key_path"],
		Passphrase:        resolveINIEnv(kv["passphrase"], kv["passphrase_env"]),
		Password:          resolveINIEnv(kv["password"], kv["password_env"]),
		DefaultCWD:        kv["default_cwd"],
		Tags:              kv["tags"],
		AllowSudo:         allowSudo,
		ConnectTimeoutSec: timeoutSec,
		InsecureHostKey:   insecure,
		Description:       kv["description"],
		CacheEnabled:      cacheEnabled,
		CacheTTLSec:       cacheTTL,
		IndexedPaths:      idxPaths,
		ExcludeGlobs:      splitCSV(kv["exclude_globs"]),
	})
}

func (s *Store) mergeINIProfile(prof SSHProfile) {
	prof.HasPassphrase = prof.Passphrase != ""
	prof.HasPassword = prof.Password != ""
	for i, cur := range s.settings.SSHProfiles {
		if strings.EqualFold(cur.Name, prof.Name) {
			mergeProfileSecrets(&prof, cur, false, false)
			prof.HasPassphrase = prof.Passphrase != ""
			prof.HasPassword = prof.Password != ""
			s.settings.SSHProfiles[i] = prof
			return
		}
	}
	s.settings.SSHProfiles = append(s.settings.SSHProfiles, prof)
}

// DumpINI renders the active configuration as a redacted INI document.
func (s *Store) DumpINI() string {
	st := s.Redacted()
	rt := s.INIRuntime()
	var sb strings.Builder
	fmt.Fprintf(&sb, "[server]\nport = %d\nbind = %s\nlan = %v\nhostname = %s\npublic_url = %s\nproject_root = %s\ndata_dir = %s\nmode = %s\ncache_mb = %d\n\n",
		rt.Port, rt.Bind, boolPtrVal(rt.LAN), rt.Hostname, rt.PublicURL, st.ProjectRoot, s.homeDir, st.Mode, st.CacheMB)
	fmt.Fprintf(&sb, "[limits]\nmax_concurrency = %d\nmax_file_size_bytes = %d\nmax_output_chars = %d\nmax_batch_steps = %d\napproval_timeout_sec = %d\ndefault_cmd_timeout_sec = %d\nmax_cmd_timeout_sec = %d\nterminal_ring_bytes = %d\nmax_terminals = %d\n\n",
		st.MaxConcurrency, st.MaxFileSizeBytes, st.MaxOutputChars, st.MaxBatchSteps, st.ApprovalTimeoutSec, st.DefaultCmdTimeoutSec, st.MaxCmdTimeoutSec, st.Terminal.RingBytes, st.Terminal.MaxTerminals)
	fmt.Fprintf(&sb, "[security]\nfolder_jail = %v\nprotect_data_dir = %v\nblock_admin_on_tunnels = %v\nallow_sudo = %v\nsudo_command = %s\nextra_allowed_hosts = %s\n\n",
		st.FolderJail, st.ProtectDataDir, st.BlockAdminOnTunnels, st.AllowSudo, st.SudoCommand, strings.Join(st.ExtraAllowedHosts, ","))
	fmt.Fprintf(&sb, "[mcp]\ninclude_timestamp_ack = %v\nauto_inject_bootstrap = %v\ninclude_system_info = %v\ninclude_ssh_roster = %v\n\n",
		st.MCP.IncludeTimestampAck, st.MCP.AutoInjectBootstrap, st.MCP.IncludeSystemInfo, st.MCP.IncludeSSHRoster)
	fmt.Fprintf(&sb, "[history]\nenabled = %v\ndb_path = %s\nmax_entries = %d\nretention_days = %d\nmax_output_store_bytes = %d\nredact_secrets = %v\n\n",
		st.History.Enabled, st.History.DBPath, st.History.MaxEntries, st.History.RetentionDays, st.History.MaxOutputStoreBytes, st.History.RedactSecrets)
	fmt.Fprintf(&sb, "[logging]\nlevel = %s\njson = %v\nfile = %s\nmax_entries = %d\npprof = %v\n\n", st.LogLevel, boolPtrVal(rt.LogJSON), rt.LogFile, st.LogMaxEntries, boolPtrVal(rt.Pprof))
	fmt.Fprintf(&sb, "[safety]\nenabled = %v\nblock_destructive = %v\nblock_system_paths = %v\nblock_credentials = %v\nescalate_high_risk = %v\nstrict_git = %v\n",
		st.Safety.Enabled, st.Safety.BlockDestructive, st.Safety.BlockSystemPaths, st.Safety.BlockCredentials, st.Safety.EscalateHighRisk, st.Safety.StrictGit)
	for _, p := range st.SSHProfiles {
		fmt.Fprintf(&sb, "\n[ssh.%s]\nhost = %s\nport = %d\nuser = %s\nkey_path = %s\ndefault_cwd = %s\nallow_sudo = %v\ninsecure_host_key = %v\ncache_enabled = %v\ncache_ttl_sec = %d\ndescription = %s\n",
			p.Name, p.Host, p.Port, p.User, p.KeyPath, p.DefaultCWD, p.AllowSudo, p.InsecureHostKey, p.CacheEnabled, p.CacheTTLSec, p.Description)
	}
	return sb.String()
}

func boolPtrVal(b *bool) bool {
	return b != nil && *b
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func resolveINIEnv(direct, envName string) string {
	if strings.TrimSpace(direct) != "" {
		return direct
	}
	if key := strings.TrimSpace(envName); key != "" {
		return os.Getenv(key)
	}
	return ""
}

func parseINIOptionalInt(raw string, dst *int) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalInt64(raw string, dst *int64) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalBool(raw string, dst *bool) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalBoolPtr(raw string, dst **bool) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = &v
	return nil
}

// EnsureConfigINI resolves the target config.ini path and creates it from template if missing.
func EnsureConfigINI(explicit string) (string, error) {
	homeDir, err := defaultHomeDir("")
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(explicit)
	if target != "" {
		target = expandHome(target)
	} else if info, err := os.Stat("config.ini"); err == nil && !info.IsDir() {
		target = "config.ini"
	} else {
		target = filepath.Join(homeDir, "config.ini")
	}
	if _, err := os.Stat(target); err == nil {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	body := DefaultConfigINITemplate
	if raw, err := os.ReadFile("config.ini.example"); err == nil && len(raw) > 0 {
		body = string(raw)
	}
	if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

// DefaultConfigINITemplate is the starter config.ini written by `cleanrelay conf`.
const DefaultConfigINITemplate = `# cleanRelay_Go Configuration
# Precedence: CLI flags > CLEANRELAY_* env > config.ini > ~/.cleanrelay/config.json > defaults

[server]
port = 9494                   # 0 = pick random unused port
lan = false                   # true = expose WebUI on whole LAN (IPv4 + IPv6 + QR)
mode = yolo                   # yolo | permission | readonly
cache_mb = 64
no_tunnel = false
no_qr = false
quiet = false
no_open = false
stdio = false

[limits]
max_concurrency = 8
max_batch_steps = 32
max_output_chars = 40000
approval_timeout_sec = 120

[security]
folder_jail = false
protect_data_dir = true
block_admin_on_tunnels = true
allow_sudo = false
# token_env = CLEANRELAY_TOKEN

[history]
enabled = true
max_entries = 50000
retention_days = 90
redact_secrets = true

[logging]
level = info                  # trace | debug | info | warn | error
json = false

[tunnel]
# cf_token_env = CLEANRELAY_CF_TOKEN
# cf_bin = /usr/local/bin/cloudflared

[instructions]
# file = GEMINI.md
# text = "Always run make test before reporting completion."

[safety]
enabled = true
block_destructive = true
block_system_paths = true
block_credentials = true
escalate_high_risk = true
strict_git = true

# [ssh.openwrt]
# host = 192.168.1.1
# port = 22
# user = root
# key_path = ~/.ssh/id_ed25519
# default_cwd = /root
# description = OpenWrt router
`
