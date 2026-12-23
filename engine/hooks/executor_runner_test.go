package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
)

// recordingExecutor captures Exec requests and replays a canned result.
type recordingExecutor struct {
	reqs   []executor.ExecRequest
	result executor.ExecResult
	err    error
}

func (e *recordingExecutor) Exec(_ context.Context, req executor.ExecRequest) (executor.ExecResult, error) {
	e.reqs = append(e.reqs, req)
	return e.result, e.err
}

func (e *recordingExecutor) Start(context.Context, executor.ExecRequest, executor.StartOptions) (executor.Process, error) {
	return nil, errors.New("recordingExecutor: Start not expected in this test")
}

func (e *recordingExecutor) ReadFile(context.Context, string) ([]byte, error) { return nil, nil }
func (e *recordingExecutor) WriteFile(context.Context, string, []byte, fs.FileMode) error {
	return nil
}
func (e *recordingExecutor) MkdirAll(context.Context, string, fs.FileMode) error { return nil }
func (e *recordingExecutor) Stat(context.Context, string) (fs.FileInfo, error)   { return nil, nil }
func (e *recordingExecutor) Glob(context.Context, string) ([]string, error)      { return nil, nil }
func (e *recordingExecutor) Grep(context.Context, string, *regexp.Regexp) ([]executor.GrepMatch, error) {
	return nil, nil
}

// Given a runner wired with an executor-backed command runner and a
// PreToolUse hook, When PreToolUse fires, Then the hook command executes
// through the executor (sh -c, the runner's work dir, the JSON event on
// stdin with session/tool/cwd filled) and its stdout/stderr map to the
// decision's feedback and warning.
func TestExecutorCommandRunnerRoutesThroughExecutor(t *testing.T) {
	fake := &recordingExecutor{result: executor.ExecResult{
		Stdout: []byte("ok\n"),
		Stderr: []byte("careful\n"),
	}}
	cfg := Config{PreToolUse: []Entry{{Hooks: []Hook{{Type: "command", Command: "policy check"}}}}}
	r := NewRunner(cfg, "/work/dir", "sess-1", WithCommandRunner(ExecutorCommandRunner(fake)))

	d, err := r.PreToolUse(t.Context(), "Bash", map[string]any{"command": "ls"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Allowed {
		t.Fatal("expected allow")
	}
	if d.Feedback != "ok" || d.Warning != "careful" {
		t.Fatalf("feedback/warning = %q/%q", d.Feedback, d.Warning)
	}

	if len(fake.reqs) != 1 {
		t.Fatalf("executor saw %d requests, want 1", len(fake.reqs))
	}
	req := fake.reqs[0]
	if req.Name != "sh" || len(req.Args) != 2 || req.Args[0] != "-c" || req.Args[1] != "policy check" {
		t.Fatalf("request = %+v", req)
	}
	if req.Dir != "/work/dir" {
		t.Fatalf("dir = %q", req.Dir)
	}
	var ev Event
	if err := json.Unmarshal(req.Stdin, &ev); err != nil {
		t.Fatalf("stdin is not the event payload: %v", err)
	}
	if ev.SessionID != "sess-1" || ev.ToolName != "Bash" || ev.CWD != "/work/dir" {
		t.Fatalf("event = %+v", ev)
	}
}

// Given an executor result of exit code 2 with a message on stdout,
// When PreToolUse runs the hook, Then the decision denies with the
// message as feedback.
func TestExecutorCommandRunnerDenyPassthrough(t *testing.T) {
	fake := &recordingExecutor{result: executor.ExecResult{
		Stdout:   []byte("blocked by policy\n"),
		ExitCode: 2,
	}}
	cfg := Config{PreToolUse: []Entry{{Hooks: []Hook{{Type: "command", Command: "deny"}}}}}
	r := NewRunner(cfg, "/tmp", "s1", WithCommandRunner(ExecutorCommandRunner(fake)))

	d, err := r.PreToolUse(t.Context(), "Bash", map[string]any{"command": "rm"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Allowed {
		t.Fatal("expected deny on exit code 2")
	}
	if !strings.Contains(d.Feedback, "blocked by policy") {
		t.Fatalf("feedback = %q", d.Feedback)
	}
}

// Given an executor that fails to spawn, When the command runner executes,
// Then the executor's error surfaces verbatim.
func TestExecutorCommandRunnerErrorPassthrough(t *testing.T) {
	fake := &recordingExecutor{err: errors.New("spawn failed")}
	run := ExecutorCommandRunner(fake)
	if _, err := run(t.Context(), "cmd", "stdin", "/tmp"); err == nil || !strings.Contains(err.Error(), "spawn failed") {
		t.Fatalf("err = %v", err)
	}
}

// The ctx-resolved runner (design §10.2 M-7): Given a run executor
// injected into the context (a per-run sandbox) alongside a
// construction-time executor, When hook commands execute with and without
// the ctx injection, Then the run executor wins when present and the
// construction-time executor applies without one (a nil construction
// executor falls back to the local machine).
func TestExecutorCommandRunnerPrefersRunExecutorFromContext(t *testing.T) {
	build := &recordingExecutor{}
	run := &recordingExecutor{result: executor.ExecResult{Stdout: []byte("from-run\n")}}
	runFn := ExecutorCommandRunner(build)

	ctx := runexec.WithRunExecutor(t.Context(), run)
	res, err := runFn(ctx, "hook-cmd", "stdin", "/wd")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.reqs) != 1 || len(build.reqs) != 0 {
		t.Fatalf("run/build execs = %d/%d, want 1/0", len(run.reqs), len(build.reqs))
	}
	if res.Stdout != "from-run\n" {
		t.Fatalf("stdout = %q", res.Stdout)
	}

	// Without an injected run executor the build-time executor runs.
	if _, err := runFn(t.Context(), "hook-cmd", "stdin", "/wd"); err != nil {
		t.Fatal(err)
	}
	if len(build.reqs) != 1 {
		t.Fatalf("build execs = %d, want 1", len(build.reqs))
	}
}

// Given ExecutorCommandRunner(nil), When a hook command executes,
// Then it runs on the local machine (printf hi prints hi).
func TestExecutorCommandRunnerNilExecutorFallsBackLocal(t *testing.T) {
	runFn := ExecutorCommandRunner(nil)
	res, err := runFn(t.Context(), "printf hi", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "hi" {
		t.Fatalf("stdout = %q, want hi (local fallback)", res.Stdout)
	}
}
