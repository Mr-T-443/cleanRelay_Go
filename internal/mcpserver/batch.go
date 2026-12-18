package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"cleanrelay/internal/execx"
	"cleanrelay/internal/fsops"
	"cleanrelay/internal/safety"
	"cleanrelay/internal/scheduler"
	"cleanrelay/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WriteBatchItem describes a single file operation inside a parallel write(files=[...]) call.
type WriteBatchItem struct {
	Path    string           `json:"path" jsonschema:"Target file path"`
	Content *string          `json:"content,omitempty" jsonschema:"Full file content or line patch text"`
	Old     string           `json:"old,omitempty" jsonschema:"Exact snippet to replace"`
	New     *string          `json:"new,omitempty" jsonschema:"Replacement snippet"`
	Edits   []fsops.TextEdit `json:"edits,omitempty" jsonschema:"Batch search-and-replace edits"`
	Start   int              `json:"start,omitempty" jsonschema:"1-based start line for patch"`
	End     int              `json:"end,omitempty" jsonschema:"1-based end line"`
	Append  bool             `json:"append,omitempty" jsonschema:"Append content to end of file"`
	DryRun  bool             `json:"dry_run,omitempty" jsonschema:"Preview unified diff without writing"`
	Diff    bool             `json:"diff,omitempty" jsonschema:"Include unified diff in write response"`
}

// BatchStep describes one step in a dependency-aware batch(steps=[...]) call.
type BatchStep struct {
	ID        string         `json:"id" jsonschema:"Unique step ID"`
	Tool      string         `json:"tool" jsonschema:"read | write | search | manage | exec"`
	Args      map[string]any `json:"args" jsonschema:"JSON arguments object for the tool"`
	DependsOn []string       `json:"depends_on,omitempty" jsonschema:"Step IDs that must succeed first"`
}

type batchInput struct {
	telemetry.CallInfo
	Steps    []BatchStep `json:"steps" jsonschema:"Steps to run; independent steps execute concurrently"`
	FailFast bool        `json:"fail_fast,omitempty" jsonschema:"Stop launching new steps on first failure"`
}

func (s *Server) handleRead(ctx context.Context, in readInput) (*mcp.CallToolResult, any, error) {
	if len(in.Paths) == 0 {
		p := fsops.ReadParams{
			Path: in.Path, Start: in.Start, End: in.End, Numbered: in.Numbered,
			Tree: in.Tree, Depth: in.Depth, Info: in.Info, DiffWith: in.DiffWith, Refresh: in.Refresh,
		}
		var hint resolvedPathHint
		return s.runToolWithHint(ctx, "read", in.Path, in, false, nil, &hint, func() (string, bool, error) {
			if execx.IsRemoteTarget(in.Target) {
				num := in.Numbered == nil || *in.Numbered
				return s.remoteReadCached(ctx, in.Target, in.Path, in.Start, in.End, num, in.Tree, in.Depth, in.Info, in.Refresh)
			}
			if hint.ok && hint.raw == in.Path {
				return s.fs.ReadResolved(ctx, p, hint.resolved, hint.stat)
			}
			return s.fs.Read(ctx, p)
		})
	}
	return s.runBatchRead(ctx, in)
}

func (s *Server) runBatchRead(ctx context.Context, in readInput) (*mcp.CallToolResult, any, error) {
	target := fmt.Sprintf("batch(%d paths)", len(in.Paths))
	return s.runTool(ctx, "read", target, in, false, nil, func() (string, bool, error) {
		_, _, _, limit := s.store.FastLimits()
		t0 := time.Now()
		s.hub.Log(telemetry.LevelDebug, "CONC", "read batch start count=%d workers=%d", len(in.Paths), limit)
		type itemRes struct {
			path string
			out  string
			hit  bool
			err  error
		}
		res := scheduler.RunPool(ctx, limit, in.Paths, func(c context.Context, _ int, p string) itemRes {
			var hint resolvedPathHint
			if blk := s.checkSafetyItemWithHint(c, "read", p, false, readInput{Path: p}, &hint); blk != "" {
				return itemRes{path: p, err: fmt.Errorf("%s", blk)}
			}
			rp := fsops.ReadParams{
				Path: p, Start: in.Start, End: in.End, Numbered: in.Numbered,
				Tree: in.Tree, Depth: in.Depth, Info: in.Info, DiffWith: in.DiffWith, Refresh: in.Refresh,
			}
			if execx.IsRemoteTarget(in.Target) {
				num := in.Numbered == nil || *in.Numbered
				out, hit, err := s.remoteReadCached(c, in.Target, p, in.Start, in.End, num, in.Tree, in.Depth, in.Info, in.Refresh)
				return itemRes{path: p, out: out, hit: hit, err: err}
			}
			if hint.ok && hint.raw == p {
				out, hit, err := s.fs.ReadResolved(c, rp, hint.resolved, hint.stat)
				return itemRes{path: p, out: out, hit: hit, err: err}
			}
			out, hit, err := s.fs.Read(c, rp)
			return itemRes{path: p, out: out, hit: hit, err: err}
		})
		totalLen, anyHit, errs := 112, false, 0
		for _, r := range res {
			if r.hit {
				anyHit = true
			}
			if r.err != nil {
				errs++
				totalLen += len(r.path) + len(r.err.Error()) + 20
				continue
			}
			totalLen += len(r.path) + len(r.out) + 12
		}
		var sb strings.Builder
		sb.Grow(totalLen)
		writeBatchHeader(&sb, "read", len(in.Paths), errs)
		for _, r := range res {
			if r.err != nil {
				sb.WriteString("=== ")
				sb.WriteString(r.path)
				sb.WriteString(" [ERR] ===\n")
				sb.WriteString(r.err.Error())
				sb.WriteString("\n\n")
				continue
			}
			sb.WriteString("=== ")
			sb.WriteString(r.path)
			sb.WriteString(" ===\n")
			sb.WriteString(r.out)
			sb.WriteByte('\n')
		}
		s.hub.Log(telemetry.LevelDebug, "CONC", "read batch done count=%d errs=%d (%dms)", len(in.Paths), errs, time.Since(t0).Milliseconds())
		body := sb.String()
		if errs == len(in.Paths) && errs > 0 {
			return "", anyHit, fmt.Errorf("%s", body)
		}
		return body, anyHit, nil
	})
}

func (s *Server) handleWrite(ctx context.Context, in writeInput) (*mcp.CallToolResult, any, error) {
	if len(in.Files) == 0 {
		p := fsops.WriteParams{
			Path: in.Path, Content: in.Content, Old: in.Old, New: in.New,
			Edits: in.Edits, Start: in.Start, End: in.End, Append: in.Append, DryRun: in.DryRun, Diff: in.Diff,
		}
		var hint resolvedPathHint
		return s.runToolWithHint(ctx, "write", in.Path, in, !in.DryRun,
			func() (string, string, string, error) {
				if execx.IsRemoteTarget(in.Target) {
					return in.Path, fmt.Sprintf("Remote write [%s] %s", in.Target, in.Path), "", nil
				}
				return s.fs.PreviewWrite(p)
			}, &hint,
			func() (string, bool, error) {
				if execx.IsRemoteTarget(in.Target) {
					out, err := s.writeRemoteFile(ctx, in.Target, p)
					return out, false, err
				}
				lockPath := hint.resolved
				if !hint.ok || hint.raw != in.Path {
					lockPath = s.resolveForSafety(in.Path)
				}
				unlock := s.pathLock.Lock(lockPath)
				defer unlock()
				out, err := s.fs.Write(p)
				return out, false, err
			})
	}
	return s.runBatchWrite(ctx, in)
}

func (s *Server) runBatchWrite(ctx context.Context, in writeInput) (*mcp.CallToolResult, any, error) {
	mut := false
	for _, f := range in.Files {
		if !f.DryRun {
			mut = true
			break
		}
	}
	if blk := s.preflightWriteBatch(ctx, in.Files); blk != nil {
		return blk, nil, nil
	}
	target := fmt.Sprintf("batch(%d files)", len(in.Files))
	return s.runTool(ctx, "write", target, in, mut,
		func() (string, string, string, error) {
			return target, fmt.Sprintf("Write %d files", len(in.Files)), previewWriteBatch(in.Files), nil
		},
		func() (string, bool, error) {
			return s.execWriteBatch(ctx, in.Target, in.Files)
		})
}

func (s *Server) preflightWriteBatch(ctx context.Context, files []WriteBatchItem) *mcp.CallToolResult {
	for _, f := range files {
		if blk := s.checkSafetyItem(ctx, "write", f.Path, !f.DryRun, writeInput{Path: f.Path}); blk != "" {
			return errResult(blk)
		}
	}
	return nil
}

func previewWriteBatch(files []WriteBatchItem) string {
	var sb strings.Builder
	for _, f := range files {
		fmt.Fprintf(&sb, "- %s (dry_run=%v)\n", f.Path, f.DryRun)
	}
	return sb.String()
}

func (s *Server) execWriteBatch(ctx context.Context, target string, files []WriteBatchItem) (string, bool, error) {
	_, _, _, limit := s.store.FastLimits()
	t0 := time.Now()
	s.hub.Log(telemetry.LevelInfo, "CONC", "write batch start files=%d workers=%d", len(files), limit)
	type writeRes struct {
		path string
		out  string
		err  error
		ms   int64
	}
	res := scheduler.RunPool(ctx, limit, files, func(c context.Context, _ int, f WriteBatchItem) writeRes {
		st := time.Now()
		wp := fsops.WriteParams{
			Path: f.Path, Content: f.Content, Old: f.Old, New: f.New,
			Edits: f.Edits, Start: f.Start, End: f.End, Append: f.Append, DryRun: f.DryRun, Diff: f.Diff,
		}
		if execx.IsRemoteTarget(target) {
			out, err := s.writeRemoteFile(c, target, wp)
			return writeRes{path: f.Path, out: out, err: err, ms: time.Since(st).Milliseconds()}
		}
		unlock := s.pathLock.Lock(s.resolveForSafety(f.Path))
		defer unlock()
		out, err := s.fs.Write(wp)
		return writeRes{path: f.Path, out: out, err: err, ms: time.Since(st).Milliseconds()}
	})
	var sb strings.Builder
	errs := 0
	for _, r := range res {
		if r.err != nil {
			errs++
			fmt.Fprintf(&sb, "[ERR] %s (%dms): %s\n", r.path, r.ms, r.err.Error())
			continue
		}
		fmt.Fprintf(&sb, "[OK]  %s (%dms): %s\n", r.path, r.ms, r.out)
	}
	s.hub.Log(telemetry.LevelInfo, "CONC", "write batch done files=%d errs=%d (%dms)", len(files), errs, time.Since(t0).Milliseconds())
	body := formatBatchHeader("write", len(files), errs) + sb.String()
	if errs == len(files) && errs > 0 {
		return "", false, fmt.Errorf("%s", body)
	}
	return body, false, nil
}

func (s *Server) handleExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	if len(in.Cmds) == 0 {
		return s.runSingleExec(ctx, in)
	}
	return s.runBatchExec(ctx, in)
}

func (s *Server) runSingleExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	p := execx.ExecParams{
		Target: in.Target, Cmd: in.Cmd, Action: in.Action, ID: in.ID,
		Elevated: in.Elevated, TimeoutSec: in.TimeoutSec, Dir: in.Dir,
		Profile: in.Profile, Host: in.Host, User: in.User, Port: in.Port,
		Password: in.Password, KeyPath: in.KeyPath, InsecureHostKey: in.InsecureHostKey,
	}
	act := strings.ToLower(strings.TrimSpace(in.Action))
	mut := act != "list"
	target := in.Cmd
	if target == "" {
		target = strings.TrimSpace(act + " " + in.ID)
	}
	return s.runTool(ctx, "exec", target, in, mut,
		func() (string, string, string, error) { return target, "Execute " + target, "$ " + target, nil },
		func() (string, bool, error) {
			out, err := s.exec.Execute(ctx, p, s.store.ProjectRoot())
			if err == nil && mut && (act == "" || act == "run") {
				s.invalidateForTarget(resolveToolTarget(p.Target, p.Profile, p.Host))
			}
			return out, false, err
		})
}

func (s *Server) runBatchExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	for _, cmd := range in.Cmds {
		if blk := s.checkSafetyItem(ctx, "exec", cmd, true, execInput{Cmd: cmd}); blk != "" {
			return errResult(blk), nil, nil
		}
	}
	target := fmt.Sprintf("batch(%d cmds)", len(in.Cmds))
	return s.runTool(ctx, "exec", target, in, true,
		func() (string, string, string, error) {
			return target, fmt.Sprintf("Execute %d commands", len(in.Cmds)), "$ " + strings.Join(in.Cmds, "\n$ "), nil
		},
		func() (string, bool, error) {
			return s.execBatchCommands(ctx, in)
		})
}

func (s *Server) execBatchCommands(ctx context.Context, in execInput) (string, bool, error) {
	_, _, _, limit := s.store.FastLimits()
	projRoot := s.store.ProjectRoot()
	t0 := time.Now()
	s.hub.Log(telemetry.LevelInfo, "CONC", "exec batch start cmds=%d workers=%d", len(in.Cmds), limit)
	type cmdRes struct {
		cmd string
		out string
		err error
		ms  int64
	}
	res := scheduler.RunPool(ctx, limit, in.Cmds, func(c context.Context, _ int, cmd string) cmdRes {
		st := time.Now()
		out, err := s.exec.Execute(c, execx.ExecParams{
			Target: in.Target, Cmd: cmd, Elevated: in.Elevated, TimeoutSec: in.TimeoutSec, Dir: in.Dir,
			Profile: in.Profile, Host: in.Host, User: in.User, Port: in.Port,
			Password: in.Password, KeyPath: in.KeyPath, InsecureHostKey: in.InsecureHostKey,
		}, projRoot)
		return cmdRes{cmd: cmd, out: out, err: err, ms: time.Since(st).Milliseconds()}
	})
	s.invalidateForTarget(resolveToolTarget(in.Target, in.Profile, in.Host))
	var sb strings.Builder
	errs := 0
	for _, r := range res {
		if r.err != nil {
			errs++
			fmt.Fprintf(&sb, "=== $ %s [ERR %dms] ===\n%s\n%s\n\n", r.cmd, r.ms, r.err.Error(), r.out)
			continue
		}
		fmt.Fprintf(&sb, "=== $ %s [OK %dms] ===\n%s\n\n", r.cmd, r.ms, r.out)
	}
	s.hub.Log(telemetry.LevelInfo, "CONC", "exec batch done cmds=%d errs=%d (%dms)", len(in.Cmds), errs, time.Since(t0).Milliseconds())
	body := formatBatchHeader("exec", len(in.Cmds), errs) + sb.String()
	if errs == len(in.Cmds) && errs > 0 {
		return "", false, fmt.Errorf("%s", body)
	}
	return body, false, nil
}

func (s *Server) handleBatch(ctx context.Context, in batchInput) (*mcp.CallToolResult, any, error) {
	maxSteps := s.store.MaxBatchSteps()
	if len(in.Steps) > maxSteps {
		return errResult(fmt.Sprintf("batch exceeds max_batch_steps (%d > %d)", len(in.Steps), maxSteps)), nil, nil
	}
	steps, err := s.buildDAGSteps(in.Steps)
	if err != nil {
		return errResult(err.Error()), nil, nil
	}
	target := fmt.Sprintf("dag(%d steps)", len(steps))
	return s.runTool(ctx, "batch", target, in, false, nil, func() (string, bool, error) {
		_, _, _, limit := s.store.FastLimits()
		t0 := time.Now()
		s.hub.Log(telemetry.LevelInfo, "CONC", "DAG batch start steps=%d workers=%d fail_fast=%v", len(steps), limit, in.FailFast)
		nestedCtx := context.WithValue(ctx, inBatchCtxKey, true)
		results, runErr := scheduler.RunDAG(nestedCtx, limit, in.FailFast, steps)
		if runErr != nil {
			return "", false, runErr
		}
		s.hub.Log(telemetry.LevelInfo, "CONC", "DAG batch done steps=%d (%dms)", len(steps), time.Since(t0).Milliseconds())
		out, failed := formatBatchResults(results)
		if failed == len(results) && failed > 0 {
			return "", false, fmt.Errorf("%s", out)
		}
		return out, false, nil
	})
}

func (s *Server) buildDAGSteps(raw []BatchStep) ([]scheduler.Step, error) {
	steps := make([]scheduler.Step, 0, len(raw))
	for _, st := range raw {
		stepCopy := st
		if _, err := s.dispatchBatchStep(context.Background(), stepCopy, true); err != nil {
			return nil, fmt.Errorf("step %q: %w", st.ID, err)
		}
		steps = append(steps, scheduler.Step{
			ID:        stepCopy.ID,
			DependsOn: stepCopy.DependsOn,
			Fn: func(c context.Context) (string, error) {
				return s.dispatchBatchStep(c, stepCopy, false)
			},
		})
	}
	if err := scheduler.ValidateDAG(steps); err != nil {
		return nil, err
	}
	return steps, nil
}

func (s *Server) dispatchBatchStep(ctx context.Context, st BatchStep, validateOnly bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(st.Tool)) {
	case "read":
		return runStepTyped(st.Args, validateOnly, func(in readInput) (*mcp.CallToolResult, any, error) {
			return s.handleRead(ctx, in)
		})
	case "search":
		return runStepTyped(st.Args, validateOnly, func(in searchInput) (*mcp.CallToolResult, any, error) {
			return s.handleSearch(ctx, in)
		})
	case "history":
		return runStepTyped(st.Args, validateOnly, func(in historyInput) (*mcp.CallToolResult, any, error) {
			return s.handleHistory(ctx, in)
		})
	case "write":
		return runStepTyped(st.Args, validateOnly, func(in writeInput) (*mcp.CallToolResult, any, error) {
			return s.handleWrite(ctx, in)
		})
	case "manage":
		return runStepTyped(st.Args, validateOnly, func(in manageInput) (*mcp.CallToolResult, any, error) {
			return s.handleManage(ctx, in)
		})
	case "exec":
		return runStepTyped(st.Args, validateOnly, func(in execInput) (*mcp.CallToolResult, any, error) {
			return s.handleExec(ctx, in)
		})
	default:
		return "", fmt.Errorf("unsupported batch tool %q", st.Tool)
	}
}

func runStepTyped[T any](args map[string]any, validateOnly bool, fn func(T) (*mcp.CallToolResult, any, error)) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	var in T
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", err
	}
	if validateOnly {
		return "", nil
	}
	return unwrapCallResult(fn(in))
}

func unwrapCallResult(res *mcp.CallToolResult, _ any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if res == nil || len(res.Content) == 0 {
		return "", nil
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "", nil
	}
	if res.IsError {
		return "", fmt.Errorf("%s", tc.Text)
	}
	return tc.Text, nil
}

func formatBatchResults(results []scheduler.StepResult) (string, int) {
	var sb strings.Builder
	failed := 0
	for _, r := range results {
		if r.Status != "ok" {
			failed++
		}
		fmt.Fprintf(&sb, "=== [%s] %s (%dms) ===\n", strings.ToUpper(r.Status), r.ID, r.DurationMs)
		if r.Error != "" {
			fmt.Fprintf(&sb, "Error: %s\n", r.Error)
		}
		if r.Output != "" {
			sb.WriteString(r.Output)
			if !strings.HasSuffix(r.Output, "\n") {
				sb.WriteByte('\n')
			}
		}
	}
	return formatBatchHeader("batch", len(results), failed) + sb.String(), failed
}

func (s *Server) checkSafetyItem(ctx context.Context, tool, target string, mutating bool, args any) string {
	return s.checkSafetyItemWithHint(ctx, tool, target, mutating, args, nil)
}

func (s *Server) checkSafetyItemWithHint(ctx context.Context, tool, target string, mutating bool, args any, hint *resolvedPathHint) string {
	if s.safety == nil {
		return ""
	}
	v := s.safety.Evaluate(s.buildSafetyInputWithHint(tool, args, mutating, hint))
	if v.Action == safety.ActionAllow {
		return ""
	}
	s.hub.RecordSafety(telemetry.SafetyEvent{
		Tool: tool, Action: string(v.Action), RuleID: v.RuleID,
		Category: v.Category, Target: target, Reason: v.Reason,
	})
	if v.Action == safety.ActionBlock {
		return "blocked by safety hook (" + v.RuleID + "): " + v.Reason
	}
	if v.Action == safety.ActionConfirm {
		_, _, approvalSec, _ := s.store.FastLimits()
		dec, err := s.gate.RequestApproval(ctx, "", tool, target, "SAFETY ESCALATION: "+v.Reason, target, "", time.Duration(approvalSec)*time.Second)
		if err != nil || !dec.Approved {
			return "safety approval denied: " + v.Reason
		}
	}
	return ""
}
