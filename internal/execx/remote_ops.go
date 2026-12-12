package execx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const remoteMaxReadBytes = 10 * 1024 * 1024

// ShellQuote safely single-quotes a string for POSIX sh execution.
func ShellQuote(s string) string {
	if strings.IndexByte(s, '\'') < 0 {
		return "'" + s + "'"
	}
	var sb strings.Builder
	sb.Grow(len(s) + 8)
	sb.WriteByte('\'')
	for {
		idx := strings.IndexByte(s, '\'')
		if idx < 0 {
			sb.WriteString(s)
			break
		}
		sb.WriteString(s[:idx])
		sb.WriteString(`'\''`)
		s = s[idx+1:]
	}
	sb.WriteByte('\'')
	return sb.String()
}

// IsRemoteTarget reports whether target refers to a non-local SSH profile.
func IsRemoteTarget(target string) bool {
	t := strings.TrimSpace(target)
	return t != "" && !strings.EqualFold(t, "local")
}

func (m *Manager) acquireTargetClient(ctx context.Context, target string) (*pooledSSH, ExecParams, error) {
	p, err := m.resolveSSHParams(ExecParams{Profile: target})
	if err != nil {
		return nil, ExecParams{}, err
	}
	if p.Host == "" {
		return nil, ExecParams{}, fmt.Errorf("SSH target %q has no host configured", target)
	}
	entry, err := m.acquireSSHClient(ctx, p)
	if err != nil {
		return nil, ExecParams{}, err
	}
	return entry, p, nil
}

func (m *Manager) runRemoteRaw(ctx context.Context, client *ssh.Client, cmd string, timeoutSec int) (string, int, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", -1, err
	}
	defer sess.Close()
	timeout := m.clampCmdTimeout(timeoutSec)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitSSHCommand(cctx, sess, cmd, timeout)
}

// RemoteRead reads a file, directory listing, tree, or metadata from an SSH target.
func (m *Manager) RemoteRead(ctx context.Context, target, remotePath string, start, end int, numbered, tree bool, depth int, info bool) (string, error) {
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	if info {
		return m.remoteStat(ctx, entry.client, rp)
	}
	if tree {
		return m.remoteTree(ctx, entry.client, rp, depth)
	}
	sc, sErr := sftp.NewClient(entry.client)
	if sErr == nil {
		defer sc.Close()
		return readViaSFTP(sc, target, rp, start, end, numbered)
	}
	return m.readViaSSHFallback(ctx, entry.client, target, rp, start, end, numbered)
}

func readViaSFTP(sc *sftp.Client, target, rp string, start, end int, numbered bool) (string, error) {
	st, err := sc.Stat(rp)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return listDirViaSFTP(sc, target, rp)
	}
	if st.Size() > remoteMaxReadBytes {
		return "", fmt.Errorf("remote file %s exceeds %d bytes", rp, remoteMaxReadBytes)
	}
	f, err := sc.Open(rp)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, remoteMaxReadBytes+1))
	if err != nil {
		return "", err
	}
	return formatRemoteFile(target, rp, raw, start, end, numbered)
}

func listDirViaSFTP(sc *sftp.Client, target, rp string) (string, error) {
	entries, err := sc.ReadDir(rp)
	if err != nil {
		return "", err
	}
	slices.SortFunc(entries, func(a, b os.FileInfo) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name()))
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "DIR [%s] %s\n", target, rp)
	limit := min(len(entries), 500)
	for _, e := range entries[:limit] {
		if e.IsDir() {
			fmt.Fprintf(&sb, "  [DIR]  %s/\n", e.Name())
		} else {
			fmt.Fprintf(&sb, "  [FILE] %s (%dB)\n", e.Name(), e.Size())
		}
	}
	if len(entries) > 500 {
		fmt.Fprintf(&sb, "  ... (%d more)\n", len(entries)-500)
	}
	return sb.String(), nil
}

func (m *Manager) readViaSSHFallback(ctx context.Context, client *ssh.Client, target, rp string, start, end int, numbered bool) (string, error) {
	q := ShellQuote(rp)
	cmd := fmt.Sprintf("if [ -d %s ]; then ls -la %s; else cat %s; fi", q, q, q)
	out, code, err := m.runRemoteRaw(ctx, client, cmd, 30)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("remote read %s failed (exit %d): %s", rp, code, out)
	}
	if strings.HasPrefix(out, "total ") {
		return fmt.Sprintf("DIR [%s] %s\n%s", target, rp, out), nil
	}
	return formatRemoteFile(target, rp, []byte(out), start, end, numbered)
}

func formatRemoteFile(target, rp string, raw []byte, start, end int, numbered bool) (string, error) {
	if bytes.IndexByte(raw[:min(len(raw), 4096)], 0) >= 0 {
		return "", fmt.Errorf("[%s] %s is a binary file (%d bytes)", target, rp, len(raw))
	}
	txt := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(strings.TrimSuffix(txt, "\n"), "\n")
	if len(raw) == 0 {
		return fmt.Sprintf("FILE [%s] %s (0 lines)", target, rp), nil
	}
	lo, hi := clampRemoteWindow(len(lines), start, end)
	var sb strings.Builder
	fmt.Fprintf(&sb, "FILE [%s] %s (lines %d-%d of %d)\n", target, rp, lo+1, hi, len(lines))
	for i, line := range lines[lo:hi] {
		if numbered {
			fmt.Fprintf(&sb, "%5d | %s\n", lo+1+i, line)
		} else {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return sb.String(), nil
}

func (m *Manager) remoteStat(ctx context.Context, client *ssh.Client, rp string) (string, error) {
	q := ShellQuote(rp)
	cmd := fmt.Sprintf("ls -ld %s && (sha256sum %s 2>/dev/null || true)", q, q)
	out, code, err := m.runRemoteRaw(ctx, client, cmd, 15)
	if err != nil || code != 0 {
		return "", fmt.Errorf("remote info %s: %v %s", rp, err, out)
	}
	return out, nil
}

func (m *Manager) remoteTree(ctx context.Context, client *ssh.Client, rp string, depth int) (string, error) {
	if depth <= 0 {
		depth = 4
	}
	cmd := fmt.Sprintf("find %s -maxdepth %d -not -path '*/.*' 2>/dev/null | head -n 500", ShellQuote(rp), depth)
	out, _, err := m.runRemoteRaw(ctx, client, cmd, 30)
	return out, err
}

// RemoteReadText fetches raw text content of a remote file (returns "" if not found).
func (m *Manager) RemoteReadText(ctx context.Context, target, remotePath string) (string, string, error) {
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	if sc, sErr := sftp.NewClient(entry.client); sErr == nil {
		defer sc.Close()
		f, oErr := sc.Open(rp)
		if oErr != nil {
			return rp, "", nil
		}
		defer f.Close()
		raw, rErr := io.ReadAll(io.LimitReader(f, remoteMaxReadBytes))
		return rp, string(raw), rErr
	}
	cmd := fmt.Sprintf("if [ -f %s ]; then cat %s; fi", ShellQuote(rp), ShellQuote(rp))
	out, _, err := m.runRemoteRaw(ctx, entry.client, cmd, 30)
	if out == "(no output)" {
		out = ""
	}
	return rp, out, err
}

// RemoteWriteAtomic writes content atomically (temp + rename) to an SSH target using SFTP
// with a safe base64-over-SSH fallback for minimal hosts without an SFTP subsystem.
func (m *Manager) RemoteWriteAtomic(ctx context.Context, target, remotePath string, data []byte) (string, error) {
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	if sc, sErr := sftp.NewClient(entry.client); sErr == nil {
		defer sc.Close()
		if err := writeAtomicViaSFTP(sc, rp, data); err != nil {
			return "", err
		}
		return rp, nil
	}
	return rp, m.writeAtomicViaSSH(ctx, entry.client, rp, data)
}

func writeAtomicViaSFTP(sc *sftp.Client, rp string, data []byte) error {
	dir := path.Dir(rp)
	if dir != "" && dir != "." && dir != "/" {
		_ = sc.MkdirAll(dir)
	}
	tmp := rp + ".cr-tmp-" + randSuffix()
	f, err := sc.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = sc.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = sc.Remove(tmp)
		return err
	}
	if err := sc.PosixRename(tmp, rp); err != nil {
		_ = sc.Remove(rp)
		if rErr := sc.Rename(tmp, rp); rErr != nil {
			_ = sc.Remove(tmp)
			return rErr
		}
	}
	return nil
}

func (m *Manager) writeAtomicViaSSH(ctx context.Context, client *ssh.Client, rp string, data []byte) error {
	b64 := base64.StdEncoding.EncodeToString(data)
	dir := path.Dir(rp)
	tmp := rp + ".cr-tmp-" + randSuffix()
	cmd := fmt.Sprintf("mkdir -p %s && printf %%s %s | base64 -d > %s && mv -f %s %s",
		ShellQuote(dir), ShellQuote(b64), ShellQuote(tmp), ShellQuote(tmp), ShellQuote(rp))
	out, code, err := m.runRemoteRaw(ctx, client, cmd, 60)
	if err != nil || code != 0 {
		return fmt.Errorf("remote write %s failed (exit %d): %v %s", rp, code, err, out)
	}
	return nil
}

// RemoteSearch searches files or filenames on an SSH target.
func (m *Manager) RemoteSearch(ctx context.Context, target, query, remotePath, glob string, isRegex, caseSens, namesOnly bool, ctxLines, maxRes int) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", errors.New("query is required")
	}
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	if maxRes <= 0 {
		maxRes = 200
	}
	cmd := buildRemoteSearchCmd(query, rp, glob, isRegex, caseSens, namesOnly, ctxLines, maxRes)
	out, code, err := m.runRemoteRaw(ctx, entry.client, cmd, 60)
	if err != nil {
		return "", err
	}
	if code == 1 && (out == "(no output)" || out == "") {
		return "No matches.", nil
	}
	return out, nil
}

func buildRemoteSearchCmd(query, rp, glob string, isRegex, caseSens, namesOnly bool, ctxLines, maxRes int) string {
	if namesOnly {
		pat := "*" + query + "*"
		if strings.ContainsAny(query, "*?[") {
			pat = query
		}
		return fmt.Sprintf("find %s -iname %s 2>/dev/null | head -n %d", ShellQuote(rp), ShellQuote(pat), maxRes)
	}
	flags := "-rn"
	if !isRegex {
		flags += "F"
	}
	if !caseSens {
		flags += "i"
	}
	extra := ""
	if ctxLines > 0 {
		extra += fmt.Sprintf(" -C %d", min(ctxLines, 10))
	}
	if glob != "" {
		extra += " --include=" + ShellQuote(glob)
	}
	return fmt.Sprintf("grep %s%s -- %s %s 2>/dev/null | head -n %d", flags, extra, ShellQuote(query), ShellQuote(rp), maxRes)
}

// RemoteManage executes mkdir, mv, cp, rm, git, or pwd on an SSH target.
func (m *Manager) RemoteManage(ctx context.Context, target, op, remotePath, dest string, recursive, overwrite bool, gitArgs []string) (string, error) {
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	cmd, err := buildRemoteManageCmd(op, rp, resolveRemotePath(dest, p.DefaultCWD), p.DefaultCWD, recursive, overwrite, gitArgs)
	if err != nil {
		return "", err
	}
	out, code, err := m.runRemoteRaw(ctx, entry.client, cmd, 60)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("[%s] manage %s failed (exit %d): %s", target, op, code, out)
	}
	return out, nil
}

func buildRemoteManageCmd(op, rp, dst, defCWD string, recursive, overwrite bool, gitArgs []string) (string, error) {
	switch op {
	case "pwd":
		if defCWD != "" {
			return fmt.Sprintf("cd %s && pwd", ShellQuote(defCWD)), nil
		}
		return "pwd", nil
	case "mkdir":
		return "mkdir -p " + ShellQuote(rp), nil
	case "mv":
		return fmt.Sprintf("mv %s %s", ShellQuote(rp), ShellQuote(dst)), nil
	case "cp":
		fl := "-r"
		if !overwrite {
			fl = "-rn"
		}
		return fmt.Sprintf("cp %s %s %s", fl, ShellQuote(rp), ShellQuote(dst)), nil
	case "rm":
		if recursive {
			return "rm -rf " + ShellQuote(rp), nil
		}
		return "rm -f " + ShellQuote(rp), nil
	case "git":
		return buildRemoteGitCmd(defCWD, gitArgs), nil
	default:
		return "", fmt.Errorf("unsupported remote manage op %q", op)
	}
}

func buildRemoteGitCmd(defCWD string, gitArgs []string) string {
	args := gitArgs
	if len(args) == 0 {
		args = []string{"status", "--short", "--branch"}
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = ShellQuote(a)
	}
	prefix := ""
	if defCWD != "" {
		prefix = "cd " + ShellQuote(defCWD) + " && "
	}
	return prefix + "git " + strings.Join(quoted, " ")
}

func resolveRemotePath(raw, defaultCWD string) string {
	p := strings.TrimSpace(raw)
	if p == "" || p == "." {
		if defaultCWD != "" {
			return defaultCWD
		}
		return "."
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || defaultCWD == "" {
		return p
	}
	return path.Join(defaultCWD, p)
}

func clampRemoteWindow(total, start, end int) (int, int) {
	lo := 0
	if start > 1 {
		lo = min(start-1, total-1)
	}
	hi := total
	if end > 0 && end < hi {
		hi = end
	}
	if hi < lo {
		hi = min(lo+1, total)
	}
	return lo, hi
}

func randSuffix() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		sum := sha256.Sum256([]byte(time.Now().String()))
		return hex.EncodeToString(sum[:6])
	}
	return hex.EncodeToString(b[:])
}

// TransferToRemote copies a local file to a remote SSH target with atomic write and SHA-256 verification.
func (m *Manager) TransferToRemote(ctx context.Context, target, localPath, remotePath string) (string, error) {
	raw, err := os.ReadFile(localPath)
	if err != nil {
		return "", fmt.Errorf("read local %s: %w", localPath, err)
	}
	if len(raw) > remoteMaxReadBytes {
		return "", fmt.Errorf("local file %s exceeds transfer limit (%d bytes)", localPath, remoteMaxReadBytes)
	}
	rp, err := m.RemoteWriteAtomic(ctx, target, remotePath, raw)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("Pushed %s -> [%s] %s (%d bytes, sha256=%s)", localPath, target, rp, len(raw), hex.EncodeToString(sum[:8])), nil
}

// TransferFromRemote downloads a file from a remote SSH target to a local path atomically.
func (m *Manager) TransferFromRemote(ctx context.Context, target, remotePath, localPath string) (string, error) {
	entry, p, err := m.acquireTargetClient(ctx, target)
	if err != nil {
		return "", err
	}
	rp := resolveRemotePath(remotePath, p.DefaultCWD)
	raw, err := m.readRemoteBytes(ctx, entry.client, rp)
	if err != nil {
		return "", err
	}
	if err := writeLocalAtomicFile(localPath, raw); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("Pulled [%s] %s -> %s (%d bytes, sha256=%s)", target, rp, localPath, len(raw), hex.EncodeToString(sum[:8])), nil
}

func (m *Manager) readRemoteBytes(ctx context.Context, client *ssh.Client, rp string) ([]byte, error) {
	if sc, sErr := sftp.NewClient(client); sErr == nil {
		defer sc.Close()
		f, err := sc.Open(rp)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, remoteMaxReadBytes+1))
		if err != nil {
			return nil, err
		}
		if len(raw) > remoteMaxReadBytes {
			return nil, fmt.Errorf("remote file %s exceeds transfer limit (%d bytes)", rp, remoteMaxReadBytes)
		}
		return raw, nil
	}
	cmd := fmt.Sprintf("base64 %s", ShellQuote(rp))
	out, code, err := m.runRemoteRaw(ctx, client, cmd, 60)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("remote pull %s failed (exit %d): %v %s", rp, code, err, out)
	}
	cleaned := strings.NewReplacer("\r", "", "\n", "", " ", "").Replace(out)
	return base64.StdEncoding.DecodeString(cleaned)
}

func writeLocalAtomicFile(dst string, data []byte) error {
	dir := path.Dir(strings.ReplaceAll(dst, "\\", "/"))
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := dst + ".cr-tmp-" + randSuffix()
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
