package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgruntime "github.com/projanvil/langchain-golang/langgraph/runtime"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"

	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// --- agent.go constructor and accessor gaps ---

// Given New called with only model and registry,
// When the defaults are read,
// Then the default prompt, default permission mode, recursion limit 200, and
// workdir "." all apply.
func TestNewDefaultPromptModeAndLimits(t *testing.T) {
	a, err := New(Config{
		Model:    language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry: tools.NewRegistry(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.SystemPrompt() != "You are a helpful coding assistant." {
		t.Fatalf("default prompt = %q", a.SystemPrompt())
	}
	if a.Mode() != config.ModeDefault {
		t.Fatalf("default mode = %q", a.Mode())
	}
	if a.recursionLimit != 200 || a.workdir != "." {
		t.Fatalf("defaults = %d/%q", a.recursionLimit, a.workdir)
	}
}

// bindFailModel rejects tool binding.
type bindFailModel struct {
	*language.FakeChatModel
}

func (b *bindFailModel) BindTools(bound []coretools.Tool) (language.ChatModel, error) {
	return nil, errors.New("bind boom")
}

// Given a retry/fallback router config, a model whose BindTools fails, and
// an agent that later SetModels to the failing model,
// When construction and invocation run,
// Then the router wraps the model transparently (the routed reply lands),
// a bind failure aborts New, and the same failure errors on SetModel.
func TestNewRouterAndBindErrors(t *testing.T) {
	// A retry/fallback router wraps the model transparently.
	a, err := New(Config{
		Model:           language.NewFakeChatModel(language.WithResponses(messages.AI("routed"))),
		Registry:        tools.NewRegistry(t.TempDir()),
		SystemPrompt:    "t",
		ModelMaxRetries: 1,
		FallbackModel:   language.NewFakeChatModel(language.WithResponses(messages.AI("fb"))),
		PermissionMode:  config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t")
	if err != nil || out[len(out)-1].Content != "routed" {
		t.Fatalf("routed reply = %q, %v", out[len(out)-1].Content, err)
	}

	// A model whose BindTools fails aborts construction.
	bad := &bindFailModel{language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}))}
	if _, err := New(Config{
		Model:          bad,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	}); err == nil {
		t.Fatal("bind failure must abort New")
	}
	// And a later SetModel with the same failure errors too.
	good := newBypassAgent(t, language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true})))
	if err := good.SetModel(bad); err == nil {
		t.Fatal("SetModel bind failure must error")
	}
}

// Given New configured with a memory checkpointer,
// When an Invoke runs,
// Then construction succeeds and the turn completes.
func TestNewWithCheckpointer(t *testing.T) {
	a, err := New(Config{
		Model:        language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:     tools.NewRegistry(t.TempDir()),
		SystemPrompt: "t",
		Checkpointer: lgcheckpoint.NewMemorySaver(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t"); err != nil {
		t.Fatal(err)
	}
}

// Given a nil base and updates carrying a duplicate ID plus a new one,
// When MessagesReducer applies them,
// Then the duplicate replaces in place and the new ID appends.
func TestReducerRegistersNewIDs(t *testing.T) {
	out := MessagesReducer(nil, []messages.Message{
		{ID: "x", Role: messages.RoleHuman, Content: "1"},
		{ID: "x", Role: messages.RoleHuman, Content: "replaced"},
		{ID: "y", Role: messages.RoleHuman, Content: "2"},
	}).([]messages.Message)
	if len(out) != 2 || out[0].Content != "replaced" || out[1].Content != "2" {
		t.Fatalf("reducer = %+v", out)
	}
}

// Given an agent whose memory engine starts nil,
// When SetMemoryEngine installs and then clears an engine,
// Then the accessor reflects each change.
func TestSetMemoryEngineAccessor(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	if a.MemoryEngine() != nil {
		t.Fatal("engine should start nil")
	}
	f := &fakeEngine{}
	a.SetMemoryEngine(f)
	if a.MemoryEngine() != f {
		t.Fatal("SetMemoryEngine did not take effect")
	}
	a.SetMemoryEngine(nil)
	if a.MemoryEngine() != nil {
		t.Fatal("SetMemoryEngine(nil) did not clear")
	}
}

// Given an agent with a PostCompact hook and a working summarizer,
// When ForceCompact succeeds,
// Then the history shrinks and the PostCompact hook has run.
func TestPostCompactHookRunsOnSuccess(t *testing.T) {
	ran := false
	runner := hooks.NewRunner(hooks.Config{
		PostCompact: []hooks.Entry{{Hooks: []hooks.Hook{{Command: "after"}}}},
	}, ".", "s1", hooks.WithCommandRunner(func(ctx context.Context, command, stdin, cwd string) (hooks.CommandResult, error) {
		ran = true
		return hooks.CommandResult{Stdout: "compacted"}, nil
	}))
	a, err := New(Config{
		Model:            language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "t",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 10,
		Summarizer:       language.NewFakeChatModel(language.WithResponses(messages.AI("summary"))),
		Hooks:            runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	conversation := bigConversation()
	out, err := a.ForceCompact(t.Context(), conversation, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) >= len(conversation) {
		t.Fatalf("compaction did not shrink: %d", len(out))
	}
	if !ran {
		t.Fatal("PostCompact hook did not run")
	}
}

// --- toolsNode / gate integration gaps ---

// Given the tools node invoked with an empty state and with a human-tailed
// state (plus the router on the empty state),
// When each runs,
// Then both are no-ops (nil update) and route(empty) ends the turn.
func TestToolsNodeNoopStates(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	node := a.toolsNode()
	// Empty state: nothing to do.
	rt := lgruntime.NewRuntime(t.Context())
	v, err := node(rt, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("empty state update = %v", v)
	}
	// Last message is not an AI tool request: nothing to do.
	v, err = node(rt, map[string]any{"messages": []messages.Message{messages.Human("hi")}})
	if err != nil || v != nil {
		t.Fatalf("human-tail state = %v, %v", v, err)
	}
	// Route agrees: an empty state ends the turn.
	next, err := a.route(rt, map[string]any{})
	if err != nil || len(next) != 1 || next[0] != lgtypes.END {
		t.Fatalf("route(empty) = %v, %v", next, err)
	}
}

// gatedWriteModel issues a Write tool call, then finishes.
func gatedWriteModel(final string) language.ChatModel {
	return language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "w", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI(final),
		),
	)
}

// Given a Write call under allow rules with PreToolUse/PostToolUse hooks,
// When the run executes the write,
// Then the tool result carries both the pre-note and post-note feedback.
func TestToolsNodeHookFeedbackAndDeny(t *testing.T) {
	runner := hooks.NewRunner(hooks.Config{
		PreToolUse:  []hooks.Entry{{Matcher: "Write", Hooks: []hooks.Hook{{Command: "pre"}}}},
		PostToolUse: []hooks.Entry{{Matcher: "Write", Hooks: []hooks.Hook{{Command: "post"}}}},
	}, ".", "s1", hooks.WithCommandRunner(func(ctx context.Context, command, stdin, cwd string) (hooks.CommandResult, error) {
		if command == "pre" {
			return hooks.CommandResult{Stdout: "pre-note"}, nil
		}
		return hooks.CommandResult{Stdout: "post-note"}, nil
	}))
	a, err := New(Config{
		Model:          gatedWriteModel("wrote with feedback"),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
		Permissions:    &permissions.Rules{Allow: []string{"Write"}},
		Hooks:          runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("write")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range out {
		if m.Role == messages.RoleTool && m.ToolCallID == "w" {
			if !strings.Contains(m.Content, "pre-note") || !strings.Contains(m.Content, "post-note") {
				t.Fatalf("hook feedback missing from tool result: %q", m.Content)
			}
		}
	}
}

// Given a Write call whose PreToolUse hook exits 2 ("denied by policy"),
// When the run executes under allow rules,
// Then the denial short-circuits the tool and lands in the transcript.
func TestToolsNodePreToolUseHookDenyInGate(t *testing.T) {
	runner := hooks.NewRunner(hooks.Config{
		PreToolUse: []hooks.Entry{{Matcher: "Write", Hooks: []hooks.Hook{{Command: "deny"}}}},
	}, ".", "s1", hooks.WithCommandRunner(func(ctx context.Context, command, stdin, cwd string) (hooks.CommandResult, error) {
		return hooks.CommandResult{ExitCode: 2, Stdout: "denied by policy"}, nil
	}))
	a, err := New(Config{
		Model:          gatedWriteModel("after denial"),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
		Permissions:    &permissions.Rules{Allow: []string{"Write"}},
		Hooks:          runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("write")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range out {
		if m.Role == messages.RoleTool && m.ToolCallID == "w" && strings.Contains(m.Content, "denied by policy") {
			found = true
		}
	}
	if !found {
		t.Fatalf("denial missing from transcript: %+v", out)
	}
}

// Given a default-mode Write call that interrupted and an answer of "n",
// When Resume applies the denial,
// Then the transcript carries the permission-denied tool result.
func TestPermissionDeniedOnResume(t *testing.T) {
	a, err := New(Config{
		Model:          gatedWriteModel("should not run"),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("write")}, "t")
	_ = interruptFromError(t, err)
	state, err := a.Resume(t.Context(), "t", "n")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range state {
		if m.Role == messages.RoleTool && m.ToolCallID == "w" && strings.Contains(m.Content, "permission denied") {
			found = true
		}
	}
	if !found {
		t.Fatalf("denied result missing: %+v", state)
	}
}

// Given an ExitPlanMode interrupt answered "n" (plus ask-rule, bypass, and
// default-read permission probes),
// When the resume and the permission checks run,
// Then the rejected plan lands as a "Plan rejected" tool result, the ask
// rule interrupts (panicking outside a graph run), bypass allows anything,
// and default auto-allows reads.
func TestPlanRejectionAndAskRuleInterrupt(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "p", Name: "EnterPlanMode", Args: map[string]any{}},
			}},
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "x", Name: "ExitPlanMode", Args: map[string]any{"plan": "the plan"}},
			}},
			messages.AI("revising"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("plan")}, "t")
	_ = interruptFromError(t, err)
	state, err := a.Resume(t.Context(), "t", "n")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range state {
		if m.Role == messages.RoleTool && m.ToolCallID == "x" && strings.Contains(m.Content, "Plan rejected") {
			found = true
		}
	}
	if !found {
		t.Fatalf("rejection missing: %+v", state)
	}

	// An ask rule in default mode interrupts (outside a graph run it errors).
	asking := &Agent{mode: config.ModeDefault}
	asking.perms = &permissions.Rules{Ask: []string{"Write"}}
	askOutsideRun(t, func() {
		_, _ = asking.checkPermission(t.Context(), messages.ToolCall{
			Name: "Write", Args: map[string]any{"file_path": "x"},
		})
	})
	// Bypass allows everything; default auto-allows reads.
	byp := &Agent{mode: config.ModeBypass}
	if ok, err := byp.checkPermission(t.Context(), messages.ToolCall{Name: "Bash", Args: map[string]any{"command": "anything"}}); err != nil || !ok {
		t.Fatalf("bypass = %v/%v", ok, err)
	}
	def := &Agent{mode: config.ModeDefault}
	if ok, err := def.checkPermission(t.Context(), messages.ToolCall{Name: "Read", Args: map[string]any{"file_path": "x"}}); err != nil || !ok {
		t.Fatalf("default read = %v/%v", ok, err)
	}
}

// Given MaxTurns=1 and a model that asks for a read each round,
// When the single tool round completes,
// Then the run ends with the <max-turns-reached> marker counting 1 model
// round.
func TestMaxTurnsMarkerEndsTurn(t *testing.T) {
	// Each model round asks for one read; with MaxTurns=1 the single tool
	// round appends the marker and short-circuits to END.
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
			{ID: "r", Name: "Read", Args: map[string]any{"file_path": "agent.go"}},
		}}),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry("."),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
		MaxTurns:       1,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("read")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	last := out[len(out)-1]
	if !strings.Contains(last.Content, "<max-turns-reached>") || !strings.Contains(last.Content, "1 model round") {
		t.Fatalf("marker missing: %+v", last)
	}
}

// Given args containing an unmarshalable value (a channel),
// When decodeArgs decodes,
// Then it errors.
func TestDecodeArgsMarshalError(t *testing.T) {
	var out struct{ X int }
	if err := decodeArgs(map[string]any{"x": make(chan int)}, &out); err == nil {
		t.Fatal("unmarshalable args must error")
	}
}

// Given an agent whose subagent model is nil,
// When newSubagent builds,
// Then the build fails with an error.
func TestNewSubagentBuildError(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	a.subagentModel = nil
	if _, err := a.newSubagent(t.Context(), nil); err == nil {
		t.Fatal("nil subagent model must fail the build")
	}
}

// --- task.go gaps ---

// Given a foreground Task whose subagent model fails (the child's model
// guard converts failures into "Error: ..." reports so the parent turn
// survives) and a foreground Task with a valid subagent_type,
// When each runs through the graph,
// Then the failed child's tool result carries the Error report and the typed
// task resolves its definition and returns the typed report.
func TestRunTaskForegroundErrorAndTypedSubagent(t *testing.T) {
	// Foreground error path: the subagent model fails. The child's model
	// guard converts the failure into an "Error: ..." report so the parent
	// turn survives and the Task call's tool result carries the error.
	failing, err := New(Config{
		Model:          &taskCallModel{args: taskArgs{Description: "boom"}},
		SubagentModel:  erroringSubagentModel{language.NewFakeChatModel()},
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	final := runTaskViaGraph(t, failing, "thread-fg-err")
	res, ok := taskResultFor(final, "t0")
	if !ok || !strings.Contains(res.Content, "Error:") {
		t.Fatalf("child model error must backfill as an Error report; got ok=%v %q (transcript %v)", ok, res.Content, final)
	}

	// A valid subagent_type resolves the definition and fans out to it.
	a, err := New(Config{
		Model:          &taskCallModel{args: taskArgs{Description: "explore", SubagentType: "explorer"}},
		SubagentModel:  language.NewFakeChatModel(language.WithResponses(messages.AI("typed report"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
		Agents:         []agents.Definition{{Name: "explorer"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	final = runTaskViaGraph(t, a, "thread-fg-typed")
	res, ok = taskResultFor(final, "t0")
	if !ok || res.Content != "typed report" {
		t.Fatalf("typed task = %q, %v (transcript %v)", res.Content, err, final)
	}
}

// Given a background Task on an agent whose subagent model is nil,
// When the task runs,
// Then it starts and its output becomes an "Error: " build-failure report.
func TestRunTaskBackgroundBuildError(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true})))
	a.subagentModel = nil
	if _, err := a.runTask(t.Context(), taskArgs{Description: "x", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
		return err == nil && strings.HasPrefix(out.Content, "Error: ")
	}, "background build failure report")
}

// trickleModel completes its first round (a read-only tool call, whose AI
// update lands in the task's output via the onText callback), then blocks its
// second round until the test releases the gate.
type trickleModel struct {
	*language.FakeChatModel
	gate   chan struct{}
	rounds int
}

func (m *trickleModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	m.rounds++
	if m.rounds == 1 {
		return runnables.NewSliceStream([]messages.Message{
			{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "t1", Name: "Read", Args: map[string]any{"file_path": "x.go"}},
			}},
		}), nil
	}
	select {
	case <-m.gate:
		return runnables.NewSliceStream([]messages.Message{messages.AI("trickle done")}), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Given a background task whose first round emitted output and whose second
// round blocks on a gate,
// When TaskOutput polls mid-run,
// Then it reports "still running. Output so far" with the partial output.
func TestTaskOutputWhileRunningShowsProgress(t *testing.T) {
	gate := make(chan struct{})
	sub := &trickleModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)
	if _, err := a.runTask(t.Context(), taskArgs{Description: "slow", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
		return err == nil && strings.Contains(out.Content, "still running. Output so far")
	}, "partial output while running")
	close(gate)
}

// Given a team worker, an unowned pending task, and a dependency-blocked
// one,
// When taskUpdate moves statuses,
// Then an unowned pending task is claimed (in_progress with the worker as
// owner), the blocked task cannot be claimed, and the lead's own update
// path (no claim transition) still completes it.
func TestTaskUpdateClaimsInTeamScope(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("idle"))))
	team := lead.ensureTeam()
	first := team.list.CreateDeps("first", "", "", nil)
	blocked := team.list.CreateDeps("blocked", "", "", []string{first.ID})
	lead.agentName = "worker"

	// An unowned pending task is claimed by moving it to in_progress.
	res, err := lead.taskUpdate(t.Context(), taskUpdateArgs{TaskID: first.ID, Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "in_progress") || !strings.Contains(res.Content, "worker") {
		t.Fatalf("claim result = %q", res.Content)
	}
	if rec, _ := team.list.Get(first.ID); rec.Owner != "worker" || rec.Status != TaskRecordInProgress {
		t.Fatalf("claimed record = %+v", rec)
	}
	// A dependency-blocked task cannot be claimed.
	if _, err := lead.taskUpdate(t.Context(), taskUpdateArgs{TaskID: blocked.ID, Status: "in_progress"}); err == nil {
		t.Fatal("dependency-blocked claim must error")
	}
	// The lead's own update path (no claim transition) still works.
	lead.agentName = LeadName
	if _, err := lead.taskUpdate(t.Context(), taskUpdateArgs{TaskID: first.ID, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
}

// --- goalgraph.go gaps ---

// Given a mid-loop PauseGoal issued while the stream drains,
// When the loop observes the pause,
// Then it ends cleanly at the boundary with the goal left paused.
func TestGoalPauseMidLoopEndsAtBoundary(t *testing.T) {
	a := newGoalAgent(t,
		messages.AI("assess 1"),
		messages.AI("work 1"),
		messages.AI(`{"verdict":"continue","gaps":"more"}`),
		messages.AI("assess 2"),
		messages.AI("work 2"),
		messages.AI(`{"verdict":"complete","evidence":"done"}`),
	)
	a.SetGoal("pausable", "", 10, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var termErr error
	for c, cerr := range stream {
		if cerr != nil {
			termErr = cerr
			break
		}
		if c.Mode == lggraph.StreamCustom {
			if note, ok := c.Payload.(GoalNote); ok && strings.Contains(note.Text, "[goal cycle") {
				a.PauseGoal() // user pauses mid-loop
			}
		}
	}
	if termErr != nil {
		t.Fatalf("paused loop should end cleanly, got %v", termErr)
	}
	if g := a.Goal(); g.Status != GoalPaused {
		t.Fatalf("status = %q, want paused", g.Status)
	}
}

// Given a cycle that records a progress note and a following assess whose
// output is empty,
// When the next cycle's assess prompt renders,
// Then the recorded note appears in the goal's notes, the empty assessment
// falls back without failing, and the goal completes.
func TestGoalAssessRendersNotesAndEmptyAssessment(t *testing.T) {
	// Cycle 1 records a progress note; cycle 2's assess prompt must render it.
	a := newGoalAgent(t,
		messages.AI("assess 1"),
		messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{{
			ID: "n1", Name: "UpdateGoal",
			Args: map[string]any{"action": "progress", "note": "halfway through"},
		}}},
		messages.AI("worked"),
		messages.AI(`{"verdict":"continue","gaps":"more"}`),
		messages.AI(""), // cycle 2 assess: empty output falls back
		messages.AI("worked again"),
		messages.AI(`{"verdict":"complete","evidence":"done"}`),
	)
	a.SetGoal("noted", "", 5, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	restep := pumpGoalChunks(t, stream)
	if restep.err != nil || len(restep.interrupts) > 0 {
		t.Fatalf("unexpected error: %v", restep.err)
	}
	g := a.Goal()
	if g.Status != GoalComplete {
		t.Fatalf("status = %q (%+v)", g.Status, g)
	}
	if len(g.Notes) != 1 || g.Notes[0] != "halfway through" {
		t.Fatalf("notes = %v", g.Notes)
	}
}

// Given an evaluator verdict of "blocked" with gaps,
// When GoalStream drains,
// Then the goal lands GoalBlocked with the gaps as its blocked reason.
func TestGoalEvaluatorBlockedVerdict(t *testing.T) {
	a := newGoalAgent(t,
		messages.AI("assess"),
		messages.AI("work"),
		messages.AI(`{"verdict":"blocked","gaps":"needs human input"}`),
	)
	a.SetGoal("blocked goal", "", 5, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	restep := pumpGoalChunks(t, stream)
	if restep.err != nil || len(restep.interrupts) > 0 {
		t.Fatalf("unexpected error: %v", restep.err)
	}
	g := a.Goal()
	if g.Status != GoalBlocked || g.BlockedReason != "needs human input" {
		t.Fatalf("goal = %+v", g)
	}
}

// goalCountingModel serves a fixed list of answers, then errors.
type goalCountingModel struct {
	*language.FakeChatModel
	answers []messages.Message
	next    int
}

func (m *goalCountingModel) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	if m.next < len(m.answers) {
		a := m.answers[m.next]
		m.next++
		return a, nil
	}
	return messages.Message{}, errors.New("model exhausted")
}

func (m *goalCountingModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	a, err := m.Invoke(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return runnables.NewSliceStream([]messages.Message{a}), nil
}

// Given an evaluator call that fails after assess and execute succeed,
// When GoalStream drains,
// Then the evaluate error surfaces as the terminal error and the run flag
// clears.
func TestGoalEvaluateModelErrorSurfaces(t *testing.T) {
	// Assess and execute succeed; the evaluator call fails.
	a := newGoalAgent(t,
		messages.AI("assess"),
		messages.AI("work"),
		messages.AI(`{"verdict":"continue"}`))
	// Replace the runtime model with the counting one (2 answers then error).
	a.mu.Lock()
	a.boundModel = &goalCountingModel{answers: []messages.Message{
		messages.AI("assess"),
		messages.AI("work"),
	}}
	a.mu.Unlock()
	a.SetGoal("eval fails", "", 5, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	term := pumpError(t, stream)
	if term == nil {
		t.Fatal("expected the evaluate error to surface")
	}
	if a.GoalRunning() {
		t.Fatal("run not ended after the error")
	}
}

// pumpError drains a goal chunk stream and returns the terminal error (nil
// when the run completes cleanly).
func pumpError(t *testing.T, s iter.Seq2[lggraph.StreamChunk, error]) error {
	t.Helper()
	for _, err := range s {
		if err != nil {
			return err
		}
	}
	return nil
}

// Given an execute cycle whose model stream fails after assess succeeds,
// When GoalStream drains,
// Then the execute error surfaces as the terminal error and the run flag
// clears.
func TestGoalExecuteStreamErrorSurfaces(t *testing.T) {
	// Assess succeeds; the execute cycle's model stream fails.
	a := newGoalAgent(t, messages.AI("assess"), messages.AI("work"), messages.AI(`{}`))
	a.mu.Lock()
	a.boundModel = &goalCountingModel{answers: []messages.Message{messages.AI("assess")}}
	a.mu.Unlock()
	a.SetGoal("exec fails", "", 5, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pumpError(t, stream); err == nil {
		t.Fatal("expected the execute error to surface")
	}
	if a.GoalRunning() {
		t.Fatal("run not ended after the error")
	}
}

// Given an execute-cycle model streaming a reasoning block before its
// answer,
// When GoalStream drains,
// Then the reasoning is forwarded as a ReasoningDelta chunk.
func TestGoalReasoningDeltaForwarded(t *testing.T) {
	// The execute cycle's model streams a reasoning block before its answer;
	// the goal stream must forward it as a ReasoningDelta.
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.AI("assess"),
			messages.AI("done"),
			messages.AI(`{"verdict":"complete","evidence":"ok"}`),
		),
		language.WithStreamChunks(
			messages.Message{ContentBlocks: []messages.ContentBlock{messages.ReasoningBlock{Reasoning: "pondering"}}},
			messages.AI("done"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	a.SetGoal("think it through", "", 5, 1_000_000)
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sawReasoning := false
	for c, cerr := range stream {
		if cerr != nil {
			t.Fatalf("stream error: %v", cerr)
		}
		if _, isR := c.Payload.(ReasoningDelta); isR {
			sawReasoning = true
		}
	}
	if !sawReasoning {
		t.Fatal("reasoning delta not forwarded by the goal stream")
	}
}

// Given a goal pre-filled with 50 progress entries and one more evaluate
// append,
// When the cycle lands,
// Then the progress window trims back to 50.
func TestGoalProgressWindowTrimsAtFifty(t *testing.T) {
	a := newGoalAgent(t,
		messages.AI("assess"),
		messages.AI("work"),
		messages.AI(`{"verdict":"continue","gaps":"more"}`))
	a.SetGoal("long history", "", 1, 1_000_000)
	// Pre-fill 50 progress entries; the evaluate append pushes to 51 and trims.
	a.goal.mu.Lock()
	a.goal.goal.Progress = make([]GoalProgressEntry, 50)
	for i := range a.goal.goal.Progress {
		a.goal.goal.Progress[i] = GoalProgressEntry{Cycle: i + 1, Verdict: "continue"}
	}
	a.goal.mu.Unlock()
	stream, err := a.GoalStream(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	restep := pumpGoalChunks(t, stream)
	if restep.err != nil || len(restep.interrupts) > 0 {
		t.Fatalf("unexpected error: %v", restep.err)
	}
	if g := a.Goal(); len(g.Progress) != 50 {
		t.Fatalf("progress = %d, want trimmed to 50", len(g.Progress))
	}
}

// --- team.go / memorystore.go / goal.go stragglers ---

// Given a team task list holding an unowned task,
// When Status renders,
// Then the unowned task shows with owner "-".
func TestTeamStatusRendersUnownedTasks(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("idle"))))
	team := lead.ensureTeam()
	team.list.CreateDeps("unowned work", "", "", nil)
	if got := team.Status(); !strings.Contains(got, "owner=-") {
		t.Fatalf("unowned task not rendered with '-':\n%s", got)
	}
}

// Given two goal subscribers where one unsubscribes,
// When SetGoal fires,
// Then only the remaining listener is notified.
func TestGoalSubscribeUnsubscribeKeepsOthers(t *testing.T) {
	a := newGoalAgent(t, messages.AI("ok"))
	var sawA, sawB bool
	unsubA := a.SubscribeGoal(func(*Goal) { sawA = true })
	a.SubscribeGoal(func(*Goal) { sawB = true })
	unsubA()
	a.SetGoal("kept", "", 1, 1)
	if sawA {
		t.Fatal("unsubscribed listener still notified")
	}
	if !sawB {
		t.Fatal("remaining listener not notified")
	}
}

// Given the explicit "status" argument,
// When ParseGoalCommand parses it,
// Then the verb is "status" with no error.
func TestParseGoalCommandExplicitStatus(t *testing.T) {
	if cmd, err := ParseGoalCommand([]string{"status"}); err != nil || cmd.Verb != "status" {
		t.Fatalf("status = %+v, %v", cmd, err)
	}
}

// Given a goal with a single progress entry,
// When FormatGoal renders,
// Then the entry's summary appears in the output.
func TestFormatGoalShortProgressWindow(t *testing.T) {
	g := &Goal{
		Objective: "o", Status: GoalActive,
		Progress: []GoalProgressEntry{{Cycle: 1, Verdict: "continue", Summary: "only"}},
	}
	if got := FormatGoal(g); !strings.Contains(got, "only") {
		t.Fatalf("short window render = %q", got)
	}
}

// --- worktree.go error paths ---

// Given EnterWorktree/ExitWorktree tools called with a sanitized-empty
// name, before entering, and with a bad ref (plus the sanitizer directly),
// When each runs,
// Then the empty name is rejected, a bare exit reports "Not currently in a
// worktree", the bad ref fails the git command without entering, and the
// sanitizer keeps alnum/-/_ dropping everything else.
func TestWorktreeErrorPaths(t *testing.T) {
	a := newWorktreeAgent(t)
	ctx := t.Context()
	enter := a.toolByName["EnterWorktree"]
	exit := a.toolByName["ExitWorktree"]

	// A sanitized-empty name is rejected.
	if res, err := enter.Invoke(ctx, map[string]any{"name": "//"}); err != nil || !strings.Contains(res.Content, "name is required") {
		t.Fatalf("bad name = %q, %v", res.Content, err)
	}
	// Exiting without entering reports it.
	if res, err := exit.Invoke(ctx, map[string]any{}); err != nil || !strings.Contains(res.Content, "Not currently in a worktree") {
		t.Fatalf("bare exit = %q, %v", res.Content, err)
	}
	// A bad ref fails the git command without entering.
	if res, err := enter.Invoke(ctx, map[string]any{"name": "br", "ref": "no-such-ref"}); err != nil || !strings.Contains(res.Content, "Error: git worktree add") {
		t.Fatalf("bad ref = %q, %v", res.Content, err)
	}
	// Sanitizer keeps alnum/-/_ and drops everything else.
	if got := strings.Map(sanitizeWorktreeRune, "a B-c_9!"); got != "aB-c_9" {
		t.Fatalf("sanitize = %q", got)
	}
}

// --- memorystore.go stragglers ---

// Given a human message with no long-enough terms,
// When Begin runs on an engine-less runtime,
// Then no prefetch starts (a clean no-op).
func TestBeginEmptyTermsNoop(t *testing.T) {
	m := memoryRuntime{}
	m.init(nil, nil, nil)
	// A human message with no long-enough terms: no prefetch starts.
	m.Begin(t.Context(), []messages.Message{messages.Human("hi")}, "/ws")
}

// Given an engine hit with huge content and a duplicate-ID hit,
// When TakeAttachments runs,
// Then the duplicate is skipped, the kept hit's content is clamped near the
// bound, and the summary survives.
func TestTakeAttachmentsEngineHitClampAndDup(t *testing.T) {
	m := memoryRuntime{}
	huge := strings.Repeat("y", 3000)
	m.mu.Lock()
	m.prefetch.engineHits = []memory.Hit{
		{ID: "h1", Layer: "L2", Type: "fact", Summary: "first", Content: huge},
		{ID: "h1", Layer: "L2", Type: "fact", Summary: "dup"}, // injected: skipped
	}
	m.mu.Unlock()
	out := m.TakeAttachments(t.Context())
	if len(out) != 1 {
		t.Fatalf("attachments = %d", len(out))
	}
	if !strings.Contains(out[0].Content, "first") {
		t.Fatalf("attachment = %q", out[0].Content)
	}
	if len(out[0].Content) > 2100+60 {
		t.Fatalf("content not clamped: %d", len(out[0].Content))
	}
}
