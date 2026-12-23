// Host-plane tool composition against the real assembly (spec
// 2026-12-09 §1): a non-nil Tools list shapes the agent's ACTUAL tool
// surface — not just the registry's. White-box: it reads the assembled
// agent's ToolNames through the engine's app.
package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// mustHostTool builds a host tool for the surface tests.
func mustHostTool(t *testing.T, name string) coretools.Tool {
	t.Helper()
	return tools.MustTool(coretools.FromFunc(name, "test host tool",
		func(ctx context.Context, args map[string]any) (any, error) { return "ok", nil }))
}

// TestWithoutBuiltinToolsEmptySurface is the RED-GREEN TARGET (issue #1
// item 1): Given WithoutBuiltinTools with no tools and with one host tool,
// When the assembly builds, Then a nil/empty Tools list compiles to the
// EMPTY registry (the CLI builtin set never leaks back in through the
// nil-vs-empty slice footgun) and host tools remain the whole surface.
func TestWithoutBuiltinToolsEmptySurface(t *testing.T) {
	if names := agentToolNames(t, WithoutBuiltinTools()); len(names) != 0 {
		t.Fatalf("tool surface = %v, want none", names)
	}
	names := agentToolNames(t, WithoutBuiltinTools(),
		WithTools(HostTool(mustHostTool(t, "corpit_probe"), tools.CatRead)))
	if len(names) != 1 || names[0] != "corpit_probe" {
		t.Fatalf("tool surface = %v, want the host tool alone", names)
	}
}

// agentToolNames assembles an engine with the given options and reports
// the assembled agent's tool surface.
func agentToolNames(t *testing.T, opts ...Option) []string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	e, err := New(ctx, append([]Option{WithModelSpec(DefaultAnthropic)}, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e.ap.Agent.ToolNames()
}

// TestExplicitSelectionIsTheWholeSurface is the RED TARGET: Given an
// explicit selection (Use + HostTool), When the assembly builds, Then
// that selection is the ENTIRE builtin+host surface — the agent-built
// default-layer families (Task, Skill, TodoList, SendMessage, goal, cron,
// worktree, memory) are not selected and must not appear.
func TestExplicitSelectionIsTheWholeSurface(t *testing.T) {
	names := agentToolNames(t,
		WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
		WithWorkdir(t.TempDir()),
		WithTools(append(Use("Read", "Glob"), HostTool(mustHostTool(t, "kb_search"), tools.CatRead))...),
	)
	want := []string{"Read", "Glob", "kb_search"}
	if len(names) != len(want) {
		t.Fatalf("explicit selection leaked tools: got %d names (%v), want exactly %v",
			len(names), names, want)
	}
	for _, w := range want {
		if !slices.Contains(names, w) {
			t.Errorf("selected tool %q missing from the surface: %v", w, names)
		}
	}
	for _, leaked := range []string{"Task", "Skill", "TaskCreate", "SendMessage", "ScheduleCron", "GetGoal", "EnterWorktree", "recall_memory", "TodoWrite", "Bash"} {
		if slices.Contains(names, leaked) {
			t.Errorf("unselected default-layer tool %q leaked into the surface", leaked)
		}
	}
}

// TestUseBuiltinOmitReachesAgentBuiltFamilies is the RED TARGET: Given
// UseBuiltin(except...) omissions, When the assembly builds, Then the
// subtraction reaches the whole default layer — including the agent-built
// families the registry does not own (Task family, goal/cron), which the
// spec explicitly promises.
func TestUseBuiltinOmitReachesAgentBuiltFamilies(t *testing.T) {
	names := agentToolNames(t,
		WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
		WithWorkdir(t.TempDir()),
		WithTools(UseBuiltin("Bash", "Task", "ScheduleCron")),
	)
	for _, gone := range []string{"Bash", "Task", "ScheduleCron"} {
		if slices.Contains(names, gone) {
			t.Errorf("omitted tool %q still on the surface", gone)
		}
	}
	for _, kept := range []string{"Read", "Grep", "TodoWrite", "GetGoal"} {
		if !slices.Contains(names, kept) {
			t.Errorf("default-layer tool %q must survive the omission", kept)
		}
	}
}

// TestNilToolsKeepsCLIPosture is the boundary: Given nil Tools, When the
// assembly builds, Then the CLI posture holds — the full default layer
// including the agent-built families.
func TestNilToolsKeepsCLIPosture(t *testing.T) {
	names := agentToolNames(t,
		WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
		WithWorkdir(t.TempDir()),
	)
	for _, want := range []string{"Read", "Bash", "Task", "TodoWrite", "GetGoal"} {
		if !slices.Contains(names, want) {
			t.Errorf("CLI posture lost %q", want)
		}
	}
}

// writeWorkspaceSkill materializes one SKILL.md under the workdir's
// workspace layer (workdir/.woca/skills/<name>/SKILL.md).
func writeWorkspaceSkill(t *testing.T, workdir, name string) {
	t.Helper()
	dir := filepath.Join(workdir, ".woca", "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: " + name + "\ndescription: Probe skill for the surface tests.\n---\nFollow the " + name + " procedure.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSkillToolSelectable is the RED-GREEN TARGET (issue #3): Given
// Use("Skill") on an explicitly selected surface, When the assembly
// builds, Then the agent-built Skill tool is selectable — the composition
// a skills-driven session needs. Without the selection the tool stays
// off; selected without skills it still binds (armed, unadvertised),
// and a UseBuiltin omit trims it while the default layer keeps Read.
func TestSkillToolSelectable(t *testing.T) {
	t.Run("selected alongside Read", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		names := agentToolNames(t,
			WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
			WithWorkdir(ws),
			WithTools(Use("Read", "Skill")...),
		)
		if len(names) != 2 || !slices.Contains(names, "Read") || !slices.Contains(names, "Skill") {
			t.Fatalf("skill-driven surface = %v, want exactly [Read Skill]", names)
		}
	})
	t.Run("unselected stays off", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		names := agentToolNames(t,
			WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
			WithWorkdir(ws),
			WithTools(Use("Read")...),
		)
		if len(names) != 1 || names[0] != "Read" {
			t.Fatalf("surface = %v, want exactly [Read]", names)
		}
	})
	// The Skill tool is armed whenever the assembly wires its per-workspace
	// loader (SkillsFor), so a selection without skills still binds the
	// tool — same as the CLI posture on a fresh machine: nothing
	// advertises it (the manifest gate), and a call errors "unknown
	// skill". Inert weight, not a hole.
	t.Run("selected without skills binds an unadvertised tool", func(t *testing.T) {
		names := agentToolNames(t,
			WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
			WithWorkdir(t.TempDir()),
			WithTools(Use("Skill")...),
		)
		if len(names) != 1 || names[0] != "Skill" {
			t.Fatalf("surface = %v, want exactly [Skill] (armed, unadvertised)", names)
		}
	})
	t.Run("trim via UseBuiltin omit", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		names := agentToolNames(t,
			WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
			WithWorkdir(ws),
			WithTools(UseBuiltin("Skill")),
		)
		if slices.Contains(names, "Skill") {
			t.Fatalf("omitted Skill still on the surface: %v", names)
		}
		if !slices.Contains(names, "Read") {
			t.Fatalf("default layer lost Read: %v", names)
		}
	})
}

// TestSkillManifestTracksSkillTool: Given workspace skills on disk,
// When sessions build under a selected, unselected, CLI-default, and
// trimmed Skill tool, Then the available-skills manifest is advertised
// only when the composed surface carries it — a manifest pointing at an
// unbound tool sends the model into calls that cannot exist (issue #3).
func TestSkillManifestTracksSkillTool(t *testing.T) {
	systemFor := func(t *testing.T, opts ...Option) string {
		t.Helper()
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })
		opts = append([]Option{
			WithProvider("anthropic"), WithModel("claude-sonnet-4-5"),
			WithAPIKey("k"), WithBaseURL(srv.URL),
		}, opts...)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		s, err := NewSession(ctx, opts...)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		evs, err := s.Ask(ctx, "hi")
		if err != nil {
			t.Fatal(err)
		}
		for range evs {
		}
		reqs := requests()
		if len(reqs) == 0 {
			t.Fatal("no provider request captured")
		}
		return reqs[0].System
	}

	t.Run("selected Skill carries the manifest", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		if sys := systemFor(t, WithWorkdir(ws), WithTools(Use("Read", "Skill")...)); !strings.Contains(sys, "# Available skills") {
			t.Fatalf("manifest missing with Skill selected:\n%s", sys)
		}
	})
	t.Run("unselected Skill drops the manifest", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		if sys := systemFor(t, WithWorkdir(ws), WithTools(Use("Read")...)); strings.Contains(sys, "# Available skills") {
			t.Fatalf("manifest advertised an unbound Skill tool:\n%s", sys)
		}
	})
	t.Run("CLI posture keeps the manifest", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		if sys := systemFor(t, WithWorkdir(ws)); !strings.Contains(sys, "# Available skills") {
			t.Fatalf("manifest missing in the CLI posture:\n%s", sys)
		}
	})
	t.Run("trimmed Skill drops the manifest", func(t *testing.T) {
		ws := t.TempDir()
		writeWorkspaceSkill(t, ws, "kbdoc")
		if sys := systemFor(t, WithWorkdir(ws), WithTools(UseBuiltin("Skill"))); strings.Contains(sys, "# Available skills") {
			t.Fatalf("manifest advertised a trimmed Skill tool:\n%s", sys)
		}
	})
}

// countingTool is a host tool that counts invocations — the execute/not
// executed assertion for the permission paths.
func countingTool(name string, cat tools.Category, calls *int) ToolDecl {
	return HostTool(tools.MustTool(coretools.FromFunc(name, "counting host tool",
		func(ctx context.Context, args map[string]any) (any, error) {
			*calls++
			return "host-tool-ok", nil
		})), cat)
}

func runOneTurn(t *testing.T, opts ...Option) []Event {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx, opts...)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "use the tool")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	var out []Event
	for ev := range evs {
		out = append(out, ev)
	}
	return out
}

func toolCallResponse(tool string) language.ChatModel {
	return language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, Content: "Searching.", ToolCalls: []messages.ToolCall{
				{ID: "call-1", Name: tool, Args: map[string]any{"q": "woca"}},
			}},
			messages.AI("done after the tool"),
		))
}

// TestHostToolCatReadExecutesHeadless is kbcli's scenario: Given a
// declared CatRead host tool, When the model calls it with no prompt
// under the headless default, Then it executes — the category is the
// whole mechanism.
func TestHostToolCatReadExecutesHeadless(t *testing.T) {
	var calls int
	evs := runOneTurn(t,
		WithChatModel(toolCallResponse("kb_search")),
		WithWorkdir(t.TempDir()),
		WithTools(countingTool("kb_search", tools.CatRead, &calls)),
	)
	if calls != 1 {
		t.Fatalf("host tool invoked %d times, want exactly 1", calls)
	}
	var res *Result
	for _, ev := range evs {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("turn must succeed, got %+v", res)
	}
}

// TestHostToolCatWriteDeniedHeadless is the fail-closed boundary: Given a
// declared CatWrite host tool with no rule and no interrupt handler,
// When the model calls it headless, Then it is DENIED — the invocation
// never reaches the tool, but the turn still emits a terminal result.
func TestHostToolCatWriteDeniedHeadless(t *testing.T) {
	var calls int
	evs := runOneTurn(t,
		WithChatModel(toolCallResponse("fs_put")),
		WithWorkdir(t.TempDir()),
		WithTools(countingTool("fs_put", tools.CatWrite, &calls)),
	)
	if calls != 0 {
		t.Fatalf("denied tool must not execute, got %d calls", calls)
	}
	if len(evs) == 0 || evs[len(evs)-1].Type != EventResult {
		t.Fatal("turn must still emit a terminal result event")
	}
}

// TestHostRuleAllowsOwnWriteTool is Sentia's scenario: Given a CatWrite
// tool covered by the host's allow rule, When the model calls it with no
// handler, Then the rule answers the permission prompt and the tool is
// still executed.
func TestHostRuleAllowsOwnWriteTool(t *testing.T) {
	var calls int
	evs := runOneTurn(t,
		WithChatModel(toolCallResponse("corpit_put")),
		WithWorkdir(t.TempDir()),
		WithTools(countingTool("corpit_put", tools.CatWrite, &calls)),
		WithPermissionRules(permissions.Rules{Allow: []string{"corpit_put"}}),
	)
	if calls != 1 {
		t.Fatalf("host-ruled tool invoked %d times, want exactly 1", calls)
	}
	if last := evs[len(evs)-1]; last.Type != EventResult || last.Result.IsError {
		t.Fatalf("turn must succeed, got %+v", last.Result)
	}
}

// TestToolRegistryVerbatimIsTheWholeSurface is Corpit's isolation
// scenario: Given a host registry with one tool, When the assembly
// builds with WithToolRegistry, Then the verbatim registry is used as-is
// — the engine adds no builtins to it.
func TestToolRegistryVerbatimIsTheWholeSurface(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	mine := tools.NewEmptyRegistry(t.TempDir(), nil)
	mine.RegisterCategorized(tools.MustTool(coretools.FromFunc("corpit_only", "the one tool",
		func(ctx context.Context, args map[string]any) (any, error) { return "ok", nil })), tools.CatRead)

	names := agentToolNames(t,
		WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))),
		WithWorkdir(t.TempDir()),
		WithToolRegistry(mine),
	)
	if len(names) != 1 || names[0] != "corpit_only" {
		t.Fatalf("verbatim registry must be the whole surface, got %v", names)
	}
}
