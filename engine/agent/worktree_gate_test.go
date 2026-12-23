package agent

import (
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/platform/executor/fakesandbox"
	"github.com/projanvil/woca/engine/runexec"
	"github.com/projanvil/woca/engine/tools"
)

// TestEnterWorktreeSandboxGate: given a sandboxed run ctx and a local ctx
// (design §10.1 C-2 — EnterWorktree creates host-side git state, meaningless
// and unreachable during a sandboxed run),
// When the tool invokes under each,
// Then the sandboxed run is refused up front while the local ctx keeps the
// gate open (proceeding to the regular "not a git repository" reply).
func TestEnterWorktreeSandboxGate(t *testing.T) {
	dir := t.TempDir()
	a := &Agent{registry: tools.NewRegistry(dir)}
	enter := a.worktreeTools()[0]

	sbx, err := executor.NewSandbox(executor.SandboxConfig{Endpoint: fakesandbox.Addr(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sbx.Close() }()

	ctx := runexec.WithRunExecutor(t.Context(), sbx)
	res, err := enter.Invoke(ctx, map[string]any{"name": "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "not available during sandboxed runs") {
		t.Fatalf("sandboxed EnterWorktree = %q", res.Content)
	}

	// Local ctx (no injection): the gate stays open — the tool proceeds
	// to its regular "not a git repository" reply.
	res, err = enter.Invoke(t.Context(), map[string]any{"name": "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "sandboxed runs") {
		t.Fatalf("local EnterWorktree wrongly gated: %q", res.Content)
	}
}
