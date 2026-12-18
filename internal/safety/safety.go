package safety

import (
	"path/filepath"
	"regexp"
	"strings"
)

type Action string

const (
	ActionAllow   Action = "allow"
	ActionWarn    Action = "warn"
	ActionConfirm Action = "confirm"
	ActionBlock   Action = "block"
)

type Policy struct {
	Enabled          bool `json:"enabled"`
	BlockDestructive bool `json:"block_destructive"`
	BlockSystemPaths bool `json:"block_system_paths"`
	BlockCredentials bool `json:"block_credentials"`
	EscalateHighRisk bool `json:"escalate_high_risk"`
	StrictGit        bool `json:"strict_git"`
}

func DefaultPolicy() Policy {
	return Policy{
		Enabled:          true,
		BlockDestructive: true,
		BlockSystemPaths: true,
		BlockCredentials: true,
		EscalateHighRisk: true,
		StrictGit:        true,
	}
}

type Input struct {
	Tool         string
	Op           string
	Path         string
	Dest         string
	Cmd          string
	TTYInput     string
	GitArgs      []string
	ResolvedPath string
	ResolvedDest string
	Mutating     bool
}

type Verdict struct {
	Action   Action `json:"action"`
	RuleID   string `json:"rule_id,omitempty"`
	Category string `json:"category,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

type rule struct {
	id       string
	category string
	action   Action
	re       *regexp.Regexp
	reason   string
	hint     string
}

type Evaluator struct {
	homeDir   string
	homeLower string
	policy    Policy
}

var powerRules = []rule{
	{
		id: "power-state", category: "system_power", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)(^|[;&|\s])(shutdown|reboot|halt|poweroff|init\s+[06])\b`),
		reason: "system shutdown/reboot command blocked",
	},
}

var destructiveCmdRules = []rule{
	{
		id: "rm-root-or-sys", category: "destructive_fs", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)\brm\s+(-[a-z]*[rf][a-z]*\s+|--recursive\s+|--force\s+)*(/\*?|~/?|\$home/?|/etc/?|/usr/?|/bin/?|/sbin/?|/boot/?|/lib(64)?/?|/var/?|/sys/?|/proc/?|/dev/?)(\s|$|;|&|\|)`),
		reason: "catastrophic rm targeting root, home, or OS system directory",
		hint:   "Specify an explicit subdirectory inside your workspace instead",
	},
	{
		id: "disk-wipe", category: "destructive_disk", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)\b(mkfs(\.[a-z0-9]+)?|wipefs|fdisk|parted|gdisk|format\s+[a-z]:|diskpart)\b`),
		reason: "raw disk/filesystem formatting or partition modification blocked",
		hint:   "Run disk partitioning/formatting directly on the host terminal",
	},
	{
		id: "dd-block-dev", category: "destructive_disk", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)\bdd\b[^;&|\n]*\bof=/dev/(sd|hd|vd|nvme|mmcblk|xvd|loop|mapper)`),
		reason: "dd writing directly to a block device is blocked",
		hint:   "Use regular file targets inside the workspace",
	},
	{
		id: "dev-redirect", category: "destructive_disk", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)>\s*/dev/(sd|hd|vd|nvme|mmcblk|xvd)`),
		reason: "shell redirection directly to a block device is blocked",
	},
	{
		id: "fork-bomb", category: "dos", action: ActionBlock,
		re:     regexp.MustCompile(`:\s*\(\s*\)\s*\{[^}]*:\s*\|\s*:`),
		reason: "fork bomb pattern detected",
	},
	{
		id: "chmod-root", category: "destructive_perm", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)\b(chmod|chown)\s+(-[a-z]*R[a-z]*\s+)*([0-7]{3,4}|[a-z0-9_:-]+)\s+(/|\$home|~)(\s|$)`),
		reason: "recursive permission/ownership change on root or home directory is blocked",
	},
	{
		id: "reverse-shell", category: "rce_shell", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)(/dev/(tcp|udp)/|(\bnc\b|\bncat\b)[^;&|\n]*\s-e\s|\bbash\s+-i\s*>&|\bsocat\b[^;&|\n]*exec:)`),
		reason: "reverse shell or interactive socket pipe blocked",
	},
	{
		id: "win-wipe", category: "destructive_fs", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)\b(rd|rmdir)\s+/s\s+/q\s+[a-z]:(\s|$|/)|\bdel\s+/f\s+/s\s+/q\s+[a-z]:(\s|$|/)`),
		reason: "recursive Windows drive wipe blocked",
	},
	{
		id: "cleanrelay-secret-cmd", category: "credential_access", action: ActionBlock,
		re:     regexp.MustCompile(`(?i)(\.(cleanrelay|web2pc)[/\\]|(cleanrelay|web2pc)_token|(cleanrelay|web2pc)_cf_token)`),
		reason: "access to cleanRelay token/config via shell is blocked",
	},
}

var highRiskCmdRules = []rule{
	{
		id: "priv-esc", category: "privilege_escalation", action: ActionConfirm,
		re:     regexp.MustCompile(`(?i)(^|[;&|\s])(sudo|doas|pkexec|su\s+-|su\s+root)\b`),
		reason: "privilege escalation command requires explicit approval",
		hint:   "Approve in the WebUI if you intend to run with elevated privileges",
	},
	{
		id: "pipe-to-shell", category: "remote_exec", action: ActionConfirm,
		re:     regexp.MustCompile(`(?i)\b(curl|wget|fetch)\b[^|\n]*\|\s*(sh|bash|zsh|dash|ksh|python[23]?|perl|ruby)\b`),
		reason: "piping remote download directly into a shell/interpreter requires approval",
		hint:   "Download and inspect the script first, or approve in the WebUI",
	},
	{
		id: "kernel-net", category: "system_admin", action: ActionConfirm,
		re:     regexp.MustCompile(`(?i)(^|[;&|\s])(insmod|rmmod|modprobe|iptables\s+-F|nft\s+flush)\b`),
		reason: "kernel module or firewall flush command requires approval",
	},
}

func NewEvaluator(homeDir string, p Policy) *Evaluator {
	clean := filepath.Clean(homeDir)
	low := ""
	if clean != "" && clean != "." {
		low = strings.TrimRight(strings.ToLower(filepath.ToSlash(clean)), "/")
	}
	return &Evaluator{homeDir: clean, homeLower: low, policy: p}
}

func (e *Evaluator) SetPolicy(p Policy) { e.policy = p }
func (e *Evaluator) Policy() Policy     { return e.policy }

func (e *Evaluator) Evaluate(in Input) Verdict {
	if !e.policy.Enabled {
		return Verdict{Action: ActionAllow}
	}
	switch in.Tool {
	case "exec":
		return e.evalExec(in)
	case "write":
		return e.evalPaths(in, true)
	case "manage":
		return e.evalManage(in)
	case "read", "search":
		return e.evalPaths(in, false)
	default:
		return Verdict{Action: ActionAllow}
	}
}

func (e *Evaluator) evalExec(in Input) Verdict {
	for _, raw := range []string{in.Cmd, in.TTYInput} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		norm := normalizeCmd(raw)
		if v := e.matchRules(norm, destructiveCmdRules, e.policy.BlockDestructive); v.Action != ActionAllow {
			return v
		}
		if v := e.checkPower(raw, norm); v.Action != ActionAllow {
			return v
		}
		if v := e.matchHighRisk(norm); v.Action != ActionAllow {
			return v
		}
	}
	return Verdict{Action: ActionAllow}
}

func (e *Evaluator) matchRules(norm string, rules []rule, enabled bool) Verdict {
	if !enabled {
		return Verdict{Action: ActionAllow}
	}
	for _, r := range rules {
		if r.re.MatchString(norm) {
			return Verdict{Action: r.action, RuleID: r.id, Category: r.category, Reason: r.reason, Hint: r.hint}
		}
	}
	return Verdict{Action: ActionAllow}
}

func (e *Evaluator) matchHighRisk(norm string) Verdict {
	for _, r := range highRiskCmdRules {
		if !r.re.MatchString(norm) {
			continue
		}
		act := ActionWarn
		if e.policy.EscalateHighRisk {
			act = ActionConfirm
		}
		return Verdict{Action: act, RuleID: r.id, Category: r.category, Reason: r.reason, Hint: r.hint}
	}
	return Verdict{Action: ActionAllow}
}

func (e *Evaluator) evalManage(in Input) Verdict {
	if in.Op == "git" {
		return e.evalGit(in.GitArgs)
	}
	return e.evalPaths(in, in.Mutating)
}

func (e *Evaluator) evalGit(args []string) Verdict {
	if !e.policy.StrictGit {
		return Verdict{Action: ActionAllow}
	}
	if hasDangerousGitFlag(args) {
		return Verdict{
			Action: ActionBlock, RuleID: "git-flag-injection", Category: "injection",
			Reason: "blocked dangerous git config/exec flag",
			Hint:   "Use standard git subcommands without config/exec overrides",
		}
	}
	if isDestructiveGitOp(args) {
		act := ActionWarn
		if e.policy.EscalateHighRisk {
			act = ActionConfirm
		}
		return Verdict{
			Action: act, RuleID: "git-destructive", Category: "destructive_vcs",
			Reason: "destructive git operation requires confirmation",
		}
	}
	return Verdict{Action: ActionAllow}
}

func hasDangerousGitFlag(args []string) bool {
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "-c" || strings.HasPrefix(low, "-c=") ||
			strings.HasPrefix(low, "--upload-pack") ||
			strings.HasPrefix(low, "--receive-pack") ||
			strings.HasPrefix(low, "--exec") ||
			strings.HasPrefix(low, "--config-env") {
			return true
		}
	}
	return false
}

func isDestructiveGitOp(args []string) bool {
	joined := " " + strings.ToLower(strings.Join(args, " ")) + " "
	return strings.Contains(joined, " --force") || strings.Contains(joined, " -f ") ||
		strings.Contains(joined, " reset --hard") || strings.Contains(joined, " clean -f")
}

func (e *Evaluator) evalPaths(in Input, mutating bool) Verdict {
	paths := [2]string{in.ResolvedPath, in.ResolvedDest}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if v := e.checkOnePath(p, mutating); v.Action != ActionAllow {
			return v
		}
	}
	return Verdict{Action: ActionAllow}
}

func (e *Evaluator) checkOnePath(resolved string, mutating bool) Verdict {
	clean := cleanPathFast(resolved)
	slash := toLowerSlash(clean)

	if e.policy.BlockCredentials {
		if v := e.checkCredentialPath(clean, slash, mutating); v.Action != ActionAllow {
			return v
		}
	}
	if mutating && e.policy.BlockSystemPaths && isSystemPath(slash) {
		return Verdict{
			Action: ActionBlock, RuleID: "sys-protected-path", Category: "destructive_fs",
			Reason: "modifying OS system path is blocked: " + clean,
		}
	}
	return Verdict{Action: ActionAllow}
}

func cleanPathFast(p string) string {
	if filepath.Separator == '/' && len(p) > 1 && p[0] == '/' && p[len(p)-1] != '/' &&
		!strings.Contains(p, "//") && !strings.Contains(p, "/.") {
		return p
	}
	return filepath.Clean(p)
}

func (e *Evaluator) checkCredentialPath(clean, slash string, mutating bool) Verdict {
	if e.homeLower != "" && hasPathPrefixLower(e.homeLower, slash) {
		return Verdict{
			Action: ActionBlock, RuleID: "cred-cleanrelay-home", Category: "credential_access",
			Reason: "access to cleanRelay config/token directory is blocked",
		}
	}
	if isSensitiveCredentialPath(slash) {
		return Verdict{
			Action: ActionBlock, RuleID: "cred-sensitive-file", Category: "credential_access",
			Reason: "access to private key or credential store is blocked: " + filepath.Base(clean),
		}
	}
	if !mutating && isEnvOrKeyFile(pathBaseSlash(slash)) {
		act := ActionWarn
		if e.policy.EscalateHighRisk {
			act = ActionConfirm
		}
		return Verdict{
			Action: act, RuleID: "cred-env-file", Category: "credential_exposure",
			Reason: "reading potential secret/env file requires confirmation: " + filepath.Base(clean),
		}
	}
	return Verdict{Action: ActionAllow}
}

func normalizeCmd(raw string) string {
	// Collapse backslash line continuations and single-char escapes (e.g. r\m -> rm)
	s := raw
	if strings.IndexByte(s, '\\') >= 0 {
		s = strings.ReplaceAll(s, "\\\n", " ")
		s = strings.ReplaceAll(s, "\\", "")
	}
	if strings.IndexByte(s, '\'') >= 0 {
		s = strings.ReplaceAll(s, "'", "")
	}
	if strings.IndexByte(s, '"') >= 0 {
		s = strings.ReplaceAll(s, "\"", "")
	}
	return strings.Join(strings.Fields(s), " ")
}

func toLowerSlash(clean string) string {
	s := clean
	if filepath.Separator != '/' {
		s = filepath.ToSlash(s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func pathBaseSlash(slash string) string {
	if idx := strings.LastIndexByte(slash, '/'); idx >= 0 {
		return slash[idx+1:]
	}
	return slash
}

func hasPathPrefixLower(prefixLower, targetLower string) bool {
	if !strings.HasPrefix(targetLower, prefixLower) {
		return false
	}
	return len(targetLower) == len(prefixLower) || targetLower[len(prefixLower)] == '/'
}

var sensitiveCredMarkers = []struct {
	needle string
	suffix string
}{
	{"/.ssh/id_", "/.ssh/id_"},
	{"/.ssh/authorized_keys", "/.ssh/authorized_keys"},
	{"/.aws/credentials", "/.aws/credentials"},
	{"/.kube/config", "/.kube/config"},
	{"/.gnupg/", "/.gnupg"},
	{"/.netrc", "/.netrc"},
	{"/.docker/config.json", "/.docker/config.json"},
	{"/.git-credentials", "/.git-credentials"},
	{"/etc/shadow", "/etc/shadow"},
	{"/etc/gshadow", "/etc/gshadow"},
	{"/etc/sudoers", "/etc/sudoers"},
}

func isSensitiveCredentialPath(slash string) bool {
	if !strings.Contains(slash, "/.") && !strings.Contains(slash, "/etc/") {
		return false
	}
	for _, m := range sensitiveCredMarkers {
		if strings.Contains(slash, m.needle) || (m.suffix != m.needle && strings.HasSuffix(slash, m.suffix)) {
			return true
		}
	}
	return false
}

func isEnvOrKeyFile(base string) bool {
	if len(base) < 4 {
		return false
	}
	if base[0] == '.' {
		return base == ".env" || strings.HasPrefix(base, ".env.")
	}
	last := base[len(base)-1]
	if last != 'm' && last != 'y' && last != '2' {
		return false
	}
	return strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".p12")
}

var systemPathPrefixes = []string{
	"/etc", "/boot", "/usr", "/bin", "/sbin", "/lib", "/lib64",
	"/sys", "/proc", "/dev", "/system", "/library",
	"c:/windows", "c:/program files", "c:/program files (x86)",
}

func isSystemPath(slash string) bool {
	if slash == "/" {
		return true
	}
	for _, p := range systemPathPrefixes {
		if hasPathPrefixLower(p, slash) {
			return true
		}
	}
	return false
}

// Only remove literal print arguments from the power check. Never strip
// general quoted text: it could be an interpreter's command string.
var printedLiteral = regexp.MustCompile(`(?m)^([ \t]*(?:echo|printf)[ \t]+)'[^'\n]*'([ \t]*[;]|[ \t]*$)`)

func (e *Evaluator) checkPower(raw, norm string) Verdict {
	v := e.matchRules(norm, powerRules, e.policy.BlockDestructive)
	if v.Action == ActionAllow {
		return v
	}
	if strings.Contains(raw, "<<") || strings.Contains(raw, "\n") {
		// Embedded source is ambiguous. Keep explicit approval for mixed scripts.
		if strings.Contains(raw, "<<'") && !powerCommand.MatchString(raw) {
			v.Action = ActionConfirm
			v.Reason = "Power command mentioned in embedded text. Review the script before approving."
		}
		return v
	}
	return e.matchRules(normalizeCmd(printedLiteral.ReplaceAllString(raw, "${1}text${2}")), powerRules, true)
}

var powerCommand = regexp.MustCompile(`(?im)(^|[;&|])\s*((sudo|systemctl)\s+)*(shutdown|reboot|halt|poweroff|init\s+[06])\b`)
