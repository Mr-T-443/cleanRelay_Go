package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const infoKey ctxKey = "call_info"

func invoke[T any](s *Server, ctx context.Context, tool string, info telemetry.CallInfo, in T, fn func(context.Context, T) (*mcp.CallToolResult, any, error)) (*mcp.CallToolResult, any, error) {
	info = s.resolveCall(ctx, tool, info)
	result, out, err := fn(context.WithValue(ctx, infoKey, info), in)
	if dm, _ := ctx.Value(directMetaCtxKey).(*directCallMeta); dm != nil && dm.fastRPC && result != nil && result.Meta == nil {
		dm.info = info
		return result, out, err
	}
	if result != nil {
		if result.Meta == nil {
			result.Meta = mcp.Meta{}
		}
		result.Meta["task_id"] = info.TaskID
		result.Meta["model_id"] = info.ModelID
		result.Meta["from"] = info.From
		result.Meta["descrip"] = info.Descrip
	}
	return result, out, err
}

func (s *Server) resolveCall(ctx context.Context, tool string, i telemetry.CallInfo) telemetry.CallInfo {
	meta := requestFields(ctx)
	field := func(key, v string) string {
		if strings.TrimSpace(v) == "" {
			v, _ = meta[key].(string)
		}
		v = strings.Join(strings.Fields(v), " ")
		if s.redactor != nil {
			v = s.redactor.Scrub(v)
		}
		return trimLimit(v, 180)
	}
	i.TaskID = field("task_id", i.TaskID)
	if i.TaskID == "" {
		i.TaskID = fmt.Sprintf("%s-%x", tool, time.Now().UnixNano())
	}
	i.Descrip = field("descrip", i.Descrip)
	if i.Descrip == "" {
		i.Descrip = "Run the " + tool + " tool."
	}
	i.ModelID = field("model_id", i.ModelID)
	if i.ModelID == "" {
		i.ModelID = field("model", extractUsageFromContext(ctx, 0).Model)
	}
	if i.ModelID == "" {
		i.ModelID = "unknown"
	}
	client := s.hub.ClientForCall(s.sessionKey(ctx))
	i.From = resolveSource(field("from", i.From), client)
	if i.From == "unknown" && strings.HasPrefix(s.sessionKey(ctx), "oauth:") && client.Service != "" {
		i.From = client.Service
	}
	return i
}

// Attribution is a display and routing hint, never an authentication factor.
func resolveSource(declared string, c telemetry.ClientRecord) string {
	if declared != "" && !strings.EqualFold(declared, "unknown") {
		if canonical := serviceSignal(declared); canonical != "" {
			return canonical
		}
		return declared
	}
	for _, value := range []string{c.Origin, c.UserAgent, c.Name, c.Hostname} {
		if name := serviceSignal(value); name != "" {
			return name
		}
	}
	return "unknown"
}

func serviceSignal(value string) string {
	low := strings.ToLower(value)
	for _, pair := range services {
		if strings.Contains(low, pair.signal) {
			return pair.name
		}
	}
	return ""
}

var services = []struct{ signal, name string }{
	{"codex", "Codex"}, {"claude-code", "Claude Code"}, {"claude code", "Claude Code"}, {"claude_cli", "Claude Code"},
	{"gemini-cli", "Gemini CLI"}, {"gemini cli", "Gemini CLI"}, {"chatgpt", "chatgpt.com"}, {"openai", "OpenAI"},
	{"claude.ai", "claude.ai"}, {"claude.com", "claude.com"}, {"claude", "Claude"}, {"anthropic", "Anthropic"}, {"gemini", "gemini.google.com"},
	{"cursor", "Cursor"}, {"copilot", "GitHub Copilot"}, {"vscode", "VS Code"}, {"windsurf", "Windsurf"},
}

func requestFields(ctx context.Context) map[string]any {
	var meta map[string]any
	if dm, _ := ctx.Value(directMetaCtxKey).(*directCallMeta); dm != nil {
		meta = dm.meta
	}
	if req, _ := ctx.Value(reqCtxKey).(*mcp.CallToolRequest); req != nil && req.Params != nil {
		meta = req.Params.GetMeta()
	}
	return meta
}
