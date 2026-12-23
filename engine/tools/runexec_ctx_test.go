package tools

import (
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
)

// Given a registry built with a build-time executor and ctxs with and
// without a run executor injected (runexec.WithRunExecutor, design §10.1
// C-3),
// When ExecFor resolves per ctx,
// Then an injected run executor wins and a bare ctx falls back to the
// build-time executor.
func TestRegistryExecForPrefersRunExecutor(t *testing.T) {
	build := &fakeExecutor{}
	run := &fakeExecutor{}
	reg := NewRegistryWithExecutor(t.TempDir(), build)

	if got := reg.ExecFor(t.Context()); got != executor.Executor(build) {
		t.Fatalf("ExecFor without injection: got %T, want the build-time executor", got)
	}

	ctx := runexec.WithRunExecutor(t.Context(), run)
	if got := reg.ExecFor(ctx); got != executor.Executor(run) {
		t.Fatalf("ExecFor with injection: got %T, want the run executor", got)
	}
}

// Given the closure returned by ExecForFn,
// When it is called with bare and run-executor ctxs,
// Then it resolves the build executor and the injected run executor
// respectively.
func TestRegistryExecForFn(t *testing.T) {
	build := &fakeExecutor{}
	run := &fakeExecutor{}
	reg := NewRegistryWithExecutor(t.TempDir(), build)
	execFor := reg.ExecForFn()

	if execFor(t.Context()) != executor.Executor(build) {
		t.Fatal("ExecForFn without injection must return the build executor")
	}
	ctx := runexec.WithRunExecutor(t.Context(), run)
	if execFor(ctx) != executor.Executor(run) {
		t.Fatal("ExecForFn with injection must return the run executor")
	}
}

// Given a Bash tool on a registry with a build executor and a ctx carrying
// a run executor,
// When the tool invokes a command,
// Then only the run executor executes it, in the workspace dir, and its
// output is returned.
func TestBashToolUsesRunExecutorFromContext(t *testing.T) {
	dir := t.TempDir()
	build := &fakeExecutor{}
	run := &fakeExecutor{execRes: executor.ExecResult{Stdout: []byte("from-run\n")}}
	reg := NewRegistryWithExecutor(dir, build)
	tool, _ := reg.Get("Bash")

	ctx := runexec.WithRunExecutor(t.Context(), run)
	res, err := tool.Invoke(ctx, map[string]any{"command": "echo from-run"})
	if err != nil {
		t.Fatal(err)
	}
	if len(run.execs) != 1 {
		t.Fatalf("run executor saw %d execs, want 1", len(run.execs))
	}
	if len(build.execs) != 0 {
		t.Fatalf("build executor saw %d execs, want 0", len(build.execs))
	}
	if req := run.execs[0]; req.Dir != dir {
		t.Fatalf("dir = %q, want %q", req.Dir, dir)
	}
	if res.Content != "from-run\n" {
		t.Fatalf("content = %q", res.Content)
	}
}

// Given Read, Write, and Edit invoked under a ctx carrying a run executor,
// When each tool operates on files,
// Then every operation lands on the run executor and the build executor
// sees nothing.
func TestFileToolsUseRunExecutorFromContext(t *testing.T) {
	dir := t.TempDir()
	wantPath := filepath.Join(dir, "f.txt")
	build := &fakeExecutor{}
	run := &fakeExecutor{reads: map[string][]byte{wantPath: []byte("alpha\n")}}
	reg := NewRegistryWithExecutor(dir, build)
	ctx := runexec.WithRunExecutor(t.Context(), run)

	readTool, _ := reg.Get("Read")
	if _, err := readTool.Invoke(ctx, map[string]any{"file_path": "f.txt"}); err != nil {
		t.Fatal(err)
	}
	if len(build.reads) != 0 {
		t.Fatalf("build executor saw reads, want 0")
	}

	writeTool, _ := reg.Get("Write")
	if _, err := writeTool.Invoke(ctx, map[string]any{"file_path": "g.txt", "content": "x"}); err != nil {
		t.Fatal(err)
	}
	if len(build.writes) != 0 {
		t.Fatalf("build executor saw writes, want 0")
	}
	if len(run.writes) != 1 || run.writes[0].path != filepath.Join(dir, "g.txt") {
		t.Fatalf("run executor writes = %+v", run.writes)
	}

	editTool, _ := reg.Get("Edit")
	if _, err := editTool.Invoke(ctx, map[string]any{"file_path": "f.txt", "old_string": "alpha", "new_string": "beta"}); err != nil {
		t.Fatal(err)
	}
	if len(build.writes) != 0 {
		t.Fatalf("build executor saw edits, want 0")
	}
}

// Given a sub-registry built with a nil build executor the way newSubagent
// does,
// When a Bash tool invokes under a ctx carrying the parent run's executor,
// Then the run executor executes the command — sandboxed runs stay
// sandboxed in Task-spawned subagents.
func TestSubregistryResolvesRunExecutor(t *testing.T) {
	dir := t.TempDir()
	run := &fakeExecutor{execRes: executor.ExecResult{Stdout: []byte("ok\n")}}
	// Built with the local executor as fallback, like newSubagent does.
	sub := NewRegistryWithExecutor(dir, nil)
	tool, _ := sub.Get("Bash")

	ctx := runexec.WithRunExecutor(t.Context(), run)
	if _, err := tool.Invoke(ctx, map[string]any{"command": "echo ok"}); err != nil {
		t.Fatal(err)
	}
	if len(run.execs) != 1 {
		t.Fatalf("run executor saw %d execs, want 1", len(run.execs))
	}
}
