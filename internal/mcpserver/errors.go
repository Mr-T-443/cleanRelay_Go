package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"

	"cleanrelay/internal/fsops"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrorCode provides a small, stable taxonomy of machine-readable MCP tool error codes.
type ErrorCode string

const (
	ErrInvalidArgs      ErrorCode = "ERR_INVALID_ARGS"
	ErrNotFound         ErrorCode = "ERR_NOT_FOUND"
	ErrJailViolation    ErrorCode = "ERR_JAIL_VIOLATION"
	ErrSafetyBlocked    ErrorCode = "ERR_SAFETY_BLOCKED"
	ErrReadOnlyMode     ErrorCode = "ERR_READONLY_MODE"
	ErrPermissionDenied ErrorCode = "ERR_PERMISSION_DENIED"
	ErrApprovalTimeout  ErrorCode = "ERR_APPROVAL_TIMEOUT"
	ErrEditMismatch     ErrorCode = "ERR_EDIT_MISMATCH"
	ErrCmdTimeout       ErrorCode = "ERR_CMD_TIMEOUT"
	ErrSSHConnection    ErrorCode = "ERR_SSH_CONNECTION"
	ErrUserControl      ErrorCode = "ERR_USER_CONTROL"
	ErrInternal         ErrorCode = "ERR_INTERNAL"
)

// ToolError is the compact structured JSON error returned on every IsError MCP tool result.
type ToolError struct {
	OK        bool           `json:"ok"`
	Code      ErrorCode      `json:"code"`
	Retryable bool           `json:"retryable"`
	Tool      string         `json:"tool,omitempty"`
	Target    string         `json:"target,omitempty"`
	Message   string         `json:"message"`
	Hint      string         `json:"hint,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

// BatchSummary is a compact 1-line JSON header prepended to multi-item tool responses.
type BatchSummary struct {
	OK        bool   `json:"ok"`
	Partial   bool   `json:"partial,omitempty"`
	Tool      string `json:"tool"`
	Total     int    `json:"total"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
}

func writeBatchHeader(sb *strings.Builder, tool string, total, failed int) {
	succ := max(0, total-failed)
	var num [20]byte
	sb.WriteString(`{"ok":`)
	sb.Write(strconv.AppendBool(num[:0], failed == 0))
	if failed > 0 && succ > 0 {
		sb.WriteString(`,"partial":true`)
	}
	sb.WriteString(`,"tool":"`)
	sb.WriteString(tool)
	sb.WriteString(`","total":`)
	sb.Write(strconv.AppendInt(num[:0], int64(total), 10))
	sb.WriteString(`,"succeeded":`)
	sb.Write(strconv.AppendInt(num[:0], int64(succ), 10))
	sb.WriteString(`,"failed":`)
	sb.Write(strconv.AppendInt(num[:0], int64(failed), 10))
	sb.WriteString("}\n")
}

func formatBatchHeader(tool string, total, failed int) string {
	var sb strings.Builder
	sb.Grow(96)
	writeBatchHeader(&sb, tool, total, failed)
	return sb.String()
}

func errResultStructured(te ToolError) *mcp.CallToolResult {
	te.OK = false
	if te.Code == "" {
		te.Code = ErrInternal
	}
	b, _ := json.Marshal(te)
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}
}

func errResult(msg string) *mcp.CallToolResult {
	return errResultStructured(classifyMessage("", "", msg))
}

func classifyError(tool, target string, err error) ToolError {
	if err == nil {
		return ToolError{Code: ErrInternal, Tool: tool, Target: target, Message: "unknown error"}
	}
	var editErr *fsops.EditMismatchError
	if errors.As(err, &editErr) {
		return buildEditMismatchToolError(tool, target, editErr)
	}
	if errors.Is(err, os.ErrNotExist) {
		return ToolError{
			Code: ErrNotFound, Retryable: false, Tool: tool, Target: target,
			Message: err.Error(), Hint: "Verify the path with read(tree=true) or search(names_only=true).",
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ToolError{
			Code: ErrCmdTimeout, Retryable: true, Tool: tool, Target: target,
			Message: err.Error(), Hint: "Increase timeout (up to 600s) or split long work into smaller commands.",
		}
	}
	if errors.Is(err, context.Canceled) {
		return ToolError{
			Code: ErrCmdTimeout, Retryable: true, Tool: tool, Target: target,
			Message: "operation cancelled: " + err.Error(), Hint: "Retry if the cancellation was transient.",
		}
	}
	return classifyMessage(tool, target, err.Error())
}

func buildEditMismatchToolError(tool, target string, e *fsops.EditMismatchError) ToolError {
	details := map[string]any{
		"edit_index":  e.EditIndex,
		"total_lines": e.TotalLines,
	}
	if e.Matches > 1 {
		details["matches"] = e.Matches
		return ToolError{
			Code: ErrEditMismatch, Retryable: true, Tool: tool, Target: target,
			Message: e.Error(), Hint: "Include 2-3 surrounding lines in 'old' or set replace_all=true.", Details: details,
		}
	}
	if e.NearestLine > 0 {
		details["nearest_line"] = e.NearestLine
		details["nearest_snippet"] = e.NearestSnippet
	}
	return ToolError{
		Code: ErrEditMismatch, Retryable: true, Tool: tool, Target: target,
		Message: e.Error(), Hint: "Match exact whitespace/text from nearest_snippet or patch by start/end line numbers.", Details: details,
	}
}

func classifyMessage(tool, target, msg string) ToolError {
	low := strings.ToLower(msg)
	if te, ok := matchAccessOrModeError(tool, target, msg, low); ok {
		return te
	}
	if te, ok := matchRuntimeOrArgError(tool, target, msg, low); ok {
		return te
	}
	return ToolError{Code: ErrInternal, Retryable: false, Tool: tool, Target: target, Message: msg}
}

func matchAccessOrModeError(tool, target, msg, low string) (ToolError, bool) {
	switch {
	case strings.Contains(low, "safety hook") || strings.Contains(low, "safety approval"):
		return ToolError{Code: ErrSafetyBlocked, Retryable: false, Tool: tool, Target: target, Message: msg, Hint: "Operation blocked by active safety policy."}, true
	case strings.Contains(low, "read-only mode"):
		return ToolError{Code: ErrReadOnlyMode, Retryable: false, Tool: tool, Target: target, Message: msg, Hint: "Switch mode to YOLO or Permission in the WebUI to allow mutations."}, true
	case strings.Contains(low, "permission denied"):
		return ToolError{Code: ErrPermissionDenied, Retryable: false, Tool: tool, Target: target, Message: msg, Hint: "Approve in WebUI or check filesystem permissions."}, true
	case strings.Contains(low, "escapes project jail") || strings.Contains(low, "protected data directory"):
		return ToolError{Code: ErrJailViolation, Retryable: false, Tool: tool, Target: target, Message: msg, Hint: "Operate within the active workspace root or disable folder_jail in WebUI."}, true
	case strings.Contains(low, "user has interactive control") || strings.Contains(low, "human lock"):
		return ToolError{Code: ErrUserControl, Retryable: true, Tool: tool, Target: target, Message: msg, Hint: "Observe session via exec(action='read') until the user releases control."}, true
	default:
		return ToolError{}, false
	}
}

type msgErrorRule struct {
	code      ErrorCode
	retryable bool
	hint      string
	terms     []string
}

var runtimeArgRules = []msgErrorRule{
	{ErrApprovalTimeout, true, "Retry and confirm in the WebUI Approvals tab.", []string{"approval timed out"}},
	{ErrCmdTimeout, true, "Increase timeout or cancel stuck commands via exec(action='cancel').", []string{"timed out"}},
	{ErrNotFound, false, "Check target path or execution ID.", []string{"no such file", "not found"}},
	{ErrInvalidArgs, false, "Check tool parameter names and required fields.", []string{"is required", "unknown op", "unknown exec action", "pass 'content'"}},
}

func matchRuntimeOrArgError(tool, target, msg, low string) (ToolError, bool) {
	if strings.Contains(low, "knownhosts: key mismatch") {
		return ToolError{Code: ErrSSHConnection, Tool: tool, Target: target, Message: msg, Hint: "The SSH host key changed. Verify the new fingerprint independently before updating known_hosts."}, true
	}
	if strings.Contains(low, "dial tcp: lookup ") {
		return ToolError{Code: ErrSSHConnection, Tool: tool, Target: target, Message: msg, Retryable: !strings.Contains(low, "no such host"), Hint: "Hostname resolution failed. Check DNS, Tailscale MagicDNS and the SSH profile hostname."}, true
	}
	if tool == "exec" && low == "eof" {
		return ToolError{Code: ErrSSHConnection, Tool: tool, Target: target, Message: msg, Hint: "Connection closed unexpectedly. Check remote state before repeating this command."}, true
	}
	if isSSHFailureMsg(low) {
		return ToolError{
			Code: ErrSSHConnection, Retryable: true, Tool: tool, Target: target,
			Message: msg, Hint: "Verify SSH profile connectivity with manage(op='devices') or WebUI SSH test.",
		}, true
	}
	for _, r := range runtimeArgRules {
		if containsAny(low, r.terms) {
			return ToolError{Code: r.code, Retryable: r.retryable, Tool: tool, Target: target, Message: msg, Hint: r.hint}, true
		}
	}
	return ToolError{}, false
}

func isSSHFailureMsg(low string) bool {
	return strings.Contains(low, "ssh") && containsAny(low, []string{"dial", "handshake", "connection", "host key"})
}

func containsAny(s string, terms []string) bool {
	for _, t := range terms {
		if strings.Contains(s, t) {
			return true
		}
	}
	return false
}
