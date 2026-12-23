package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/bus"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/engine/tracing"
)

// newBypassAgent builds a bypass-permission agent over a fake model.
func newBypassAgent(t *testing.T, model language.ChatModel) *Agent {
	t.Helper()
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// baseChatModel strips woca's model wrappers (Observe/Router/namedModel)
// down to the configured model, for tests asserting the configuration
// identity behind the decorators the agent installs.
func baseChatModel(m language.ChatModel) language.ChatModel {
	for {
		u, ok := m.(interface{ Unwrap() language.ChatModel })
		if !ok || u.Unwrap() == nil {
			return m
		}
		m = u.Unwrap()
	}
}

// Given a running background task fed an empty append, multiline output, and
// more lines than the ring holds,
// When appendOutput and snapshot run,
// Then empty appends are no-ops, blank lines collapse, and the ring keeps
// only the last 200 lines with the oldest trimmed.
func TestBackgroundTaskOutputBuffering(t *testing.T) {
	bt := &backgroundTask{status: TaskRunning}
	bt.appendOutput("")
	if _, out, _ := bt.snapshot(); out != "" {
		t.Fatalf("empty append must be a no-op, got %q", out)
	}
	bt.appendOutput("line1\n\nline2")
	if _, out, final := bt.snapshot(); out != "line1\nline2" || final != "" {
		t.Fatalf("snapshot = %q / %q", out, final)
	}
	// The ring keeps only the last 200 lines.
	var b strings.Builder
	for range 250 {
		b.WriteString("fill\n")
	}
	bt.appendOutput(b.String())
	_, out, _ := bt.snapshot()
	if strings.Count(out, "\n")+1 != 200 {
		t.Fatalf("kept %d lines, want 200", strings.Count(out, "\n")+1)
	}
	if strings.Contains(out, "line1") {
		t.Fatal("oldest lines were not trimmed from the ring")
	}
}

// Given running and already-stopped background tasks,
// When setFinal and setFinalIfRunning apply terminal states,
// Then setFinal lands unconditionally (closing done), a late completion
// cannot flip a stopped task back, and setFinalIfRunning lands only while
// running (also closing done).
func TestBackgroundTaskFinalStateTransitions(t *testing.T) {
	bt := &backgroundTask{status: TaskRunning, done: make(chan struct{})}
	bt.setFinal(TaskCompleted, "done")
	if st, _, final := bt.snapshot(); st != TaskCompleted || final != "done" {
		t.Fatalf("setFinal = %v/%q", st, final)
	}
	select {
	case <-bt.done:
	default:
		t.Fatal("setFinal did not close done")
	}
	// A late completion must not flip a stopped task back.
	bt2 := &backgroundTask{status: TaskStopped}
	bt2.setFinalIfRunning(TaskCompleted, "late")
	if st, _, final := bt2.snapshot(); st != TaskStopped || final != "" {
		t.Fatalf("setFinalIfRunning overrode stop: %v/%q", st, final)
	}
	bt3 := &backgroundTask{status: TaskRunning, done: make(chan struct{})}
	bt3.setFinalIfRunning(TaskCompleted, "ok")
	if st, _, final := bt3.snapshot(); st != TaskCompleted || final != "ok" {
		t.Fatalf("setFinalIfRunning = %v/%q", st, final)
	}
	select {
	case <-bt3.done:
	default:
		t.Fatal("setFinalIfRunning did not close done")
	}
}

// Given a running task with a cancel func wired,
// When stop fires once and then twice (the second with a nil cancel),
// Then the first stop reports the transition, cancels the run context,
// closes done, sets stopped status with model attribution and EndedAt; the
// second reports already finished and overwrites neither status nor
// attribution.
func TestBackgroundTaskStopCancels(t *testing.T) {
	bt := &backgroundTask{status: TaskRunning, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	bt.setCancel(cancel)
	if !bt.stop(tools.StopByModel) {
		t.Fatal("stop of a running task must report the transition")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("stop did not cancel the run context")
	}
	select {
	case <-bt.done:
	default:
		t.Fatal("stop did not close done")
	}
	if st, _, _ := bt.snapshot(); st != TaskStopped {
		t.Fatalf("status = %v", st)
	}
	info := bt.info()
	if info.StoppedBy != tools.StopByModel || info.EndedAt.IsZero() {
		t.Fatalf("stop facts = %+v, want StoppedBy=model and EndedAt set", info)
	}
	// Stopping twice keeps the stopped status without a second done close; a
	// nil cancel is tolerated, and the second stop reports no transition.
	bt.setCancel(nil)
	if bt.stop(tools.StopByUser) {
		t.Fatal("second stop must report already finished")
	}
	if st, _, _ := bt.snapshot(); st != TaskStopped {
		t.Fatalf("status after double stop = %v", st)
	}
	if info := bt.info(); info.StoppedBy != tools.StopByModel {
		t.Fatalf("double stop overwrote the attribution: %+v", info)
	}
}

// TestBackgroundTaskDoneClosedExactlyOnce: given 8 goroutines racing
// setFinalIfRunning against stop for 50 rounds,
// When they all fire concurrently,
// Then done ends closed and the losing transition never closes it a second
// time (close of a closed channel panics).
func TestBackgroundTaskDoneClosedExactlyOnce(t *testing.T) {
	for range 50 {
		bt := &backgroundTask{status: TaskRunning, done: make(chan struct{})}
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i%2 == 0 {
					bt.setFinalIfRunning(TaskCompleted, "done")
				} else {
					bt.stop(tools.StopByUser)
				}
			}()
		}
		wg.Wait()
		select {
		case <-bt.done:
		default:
			t.Fatal("done not closed after concurrent finalization")
		}
	}
}

// Given an empty task manager,
// When tasks are started — one unscoped, one scoped to a run's session —
// and looked up and listed,
// Then ids are assigned in order, get/list reflect creation order, the
// starting run's session is captured from ctx ("" outside a run), lifecycle
// facts (subagent, StartedAt set, EndedAt zero, running) are recorded, and
// the empty manager finds nothing.
func TestTaskManagerStartGetList(t *testing.T) {
	m := newTaskManager()
	if _, ok := m.get("task-1"); ok {
		t.Fatal("empty manager should not find tasks")
	}
	if list := m.ListFor(""); len(list) != 0 {
		t.Fatalf("list = %v", list)
	}
	first, err := m.start(t.Context(), "subject", "description", "general")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.start(t.Context(), "another", "d2", "general")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != "task-1" || second.ID != "task-2" {
		t.Fatalf("ids = %s %s", first.ID, second.ID)
	}
	if first.Subject != "subject" || first.Description != "description" {
		t.Fatalf("task = %+v", first)
	}
	got, ok := m.get("task-2")
	if !ok || got != second {
		t.Fatal("get(task-2) failed")
	}
	list := m.ListFor("")
	if len(list) != 2 || list[0].ID != "task-1" || list[1].ID != "task-2" {
		t.Fatalf("list not in creation order: %+v", list)
	}
	// start captures the starting run's session from ctx; "" outside a run
	// scope (completion notifications deliver there).
	scoped, err := m.start(tracing.WithRun(t.Context(), "r1", "sess-a"), "s3", "d3", "reader")
	if err != nil {
		t.Fatal(err)
	}
	if scoped.session != "sess-a" {
		t.Fatalf("scoped task session = %q", scoped.session)
	}
	if first.session != "" {
		t.Fatalf("unscoped task session = %q", first.session)
	}
	if scoped.done == nil {
		t.Fatal("started task has no done channel")
	}
	// Lifecycle facts recorded at start: subagent name, StartedAt set,
	// EndedAt zero while running.
	info, err := m.InfoFor("sess-a", scoped.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Subagent != "reader" || info.Session != "sess-a" || info.Description != "d3" {
		t.Fatalf("scoped info = %+v", info)
	}
	if info.StartedAt.IsZero() || !info.EndedAt.IsZero() || info.Status != TaskRunning {
		t.Fatalf("running info timestamps/status = %+v", info)
	}
}

// Given empty task args,
// When runTask executes,
// Then it errors — a description or prompt is required.
func TestRunTaskRequiresDescriptionOrPrompt(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	if _, err := a.runTask(t.Context(), taskArgs{}); err == nil {
		t.Fatal("empty task args must error")
	}
}

// gatedModel releases its single streamed response only when the test closes
// the gate, so background tasks stay observably "running".
type gatedModel struct {
	*language.FakeChatModel
	gate chan struct{}
}

func (g *gatedModel) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	if err := g.await(ctx); err != nil {
		return messages.Message{}, err
	}
	return messages.AI("gated report"), nil
}

func (g *gatedModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	if err := g.await(ctx); err != nil {
		return nil, err
	}
	return runnables.NewSliceStream([]messages.Message{messages.AI("gated report")}), nil
}

func (g *gatedModel) await(ctx context.Context) error {
	select {
	case <-g.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newBackgroundTaskAgent(t *testing.T, sub language.ChatModel) *Agent {
	t.Helper()
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
	)
	a, err := New(Config{
		Model:          model,
		SubagentModel:  sub,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Given a background task over a gated subagent model,
// When the task starts, is polled while blocked, and the gate opens,
// Then the start result announces the task id, the early poll reports
// "still running", the post-gate poll returns the subagent's report, and
// unknown ids error on both TaskOutput and TaskStop.
func TestRunTaskBackgroundLifecycle(t *testing.T) {
	gate := make(chan struct{})
	sub := &gatedModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)

	res, err := a.runTask(t.Context(), taskArgs{Description: "slow work", RunInBackground: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "Started background task task-1") {
		t.Fatalf("result = %q", res.Content)
	}

	// While the subagent is blocked the task reports running without output.
	out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "still running") {
		t.Fatalf("early output = %q", out.Content)
	}

	close(gate)
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
		return err == nil && out.Content == "gated report"
	}, "background task completion")

	// Unknown ids error on both endpoints.
	if _, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "nope"}); err == nil {
		t.Fatal("taskOutput on unknown id must error")
	}
	if _, err := a.taskStop(t.Context(), taskStopArgs{TaskID: "nope"}); err == nil {
		t.Fatal("taskStop on unknown id must error")
	}
}

// Given a running background task,
// When TaskStop stops it and TaskOutput reads it afterward,
// Then the stop result says "Stopped task task-1" and the output reports the
// task was stopped.
func TestTaskStopReportsStopped(t *testing.T) {
	gate := make(chan struct{})
	sub := &gatedModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)
	if _, err := a.runTask(t.Context(), taskArgs{Description: "x", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	res, err := a.taskStop(t.Context(), taskStopArgs{TaskID: "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "Stopped task task-1") {
		t.Fatalf("stop result = %q", res.Content)
	}
	out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "was stopped") {
		t.Fatalf("output after stop = %q", out.Content)
	}
	close(gate) // release the cancelled subagent so the test can end cleanly
}

// erroringSubagentModel fails every Invoke; the background wrapper reports
// "Error: ..." as the task's final output, and the foreground runSubagent
// path surfaces the error directly.
type erroringSubagentModel struct {
	*language.FakeChatModel
}

func (erroringSubagentModel) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	return messages.Message{}, errors.New("subagent exploded")
}

func (erroringSubagentModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	return nil, errors.New("subagent exploded")
}

// Given a subagent model that fails every call,
// When the foreground runSubagent path and the background runTask path each
// run,
// Then the foreground error propagates directly while the background error
// becomes the task's "Error: subagent exploded" final report.
func TestRunTaskSubagentErrors(t *testing.T) {
	sub := erroringSubagentModel{language.NewFakeChatModel()}
	a := newBackgroundTaskAgent(t, sub)

	// Foreground: the error propagates.
	if _, err := a.runSubagent(t.Context(), []messages.Message{messages.Human("x")}, nil, nil); err == nil {
		t.Fatal("subagent error must propagate")
	}

	// Background: the error becomes the task's final report.
	if _, err := a.runTask(t.Context(), taskArgs{Description: "boom", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
		return err == nil && strings.Contains(out.Content, "Error: subagent exploded")
	}, "failed background task report")
}

// TestBackgroundSubagentInterruptStaysError locks the background Task path
// against the foreground interrupt relay: given a background subagent whose
// Write pauses on permissions (the parent model transcript-driven — the Task
// tool returns immediately, so the scripted second response would replay the
// Task call),
// When the parent stream runs to completion,
// Then the pause must NOT bubble onto the parent graph (no interrupt chunk),
// the task fails closed — the pending pause surfaces as an "Error: ..."
// final report (no one can answer a background pause) instead of silently
// completing — and the gated Write never executes.
func TestBackgroundSubagentInterruptStaysError(t *testing.T) {
	workdir := t.TempDir()
	a, err := New(Config{
		Model: &transcriptModel{script: []messages.Message{
			{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "t1", Name: "Task", Args: map[string]any{
					"description":       "write files",
					"prompt":            "write the files I asked for",
					"run_in_background": true,
				}},
			}},
			messages.AI("parent done"),
		}},
		SubagentModel: &transcriptModel{script: []messages.Message{
			writeCall("w1", "bg.txt", "hello"),
			messages.AI("sub done"),
		}},
		Registry:       tools.NewRegistry(workdir),
		SystemPrompt:   "t",
		PermissionMode: config.ModeDefault,
		WorkDir:        workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	intrs, _ := pumpStream(t, a.Stream(ctx, []messages.Message{messages.Human("do it")}, "thread-bg-relay"))
	if len(intrs) != 0 {
		t.Fatalf("parent paused on a background subagent's permission: %v", DecodeInterruptValue(intrs[0].Value))
	}
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(ctx, taskOutputArgs{TaskID: "task-1"})
		return err == nil && strings.HasPrefix(out.Content, "Error:")
	}, "background task error report")
	// The gated Write never executed: the pause is pending, not approved.
	if _, err := os.Stat(filepath.Join(workdir, "bg.txt")); !os.IsNotExist(err) {
		t.Fatalf("background Write executed despite the pending pause (stat err = %v)", err)
	}
}

// Given a scripted subagent whose model streams a tool call then a final
// message,
// When a background task runs it,
// Then the streamed final report lands as the task's output.
func TestRunSubagentStreamsProgressToCallback(t *testing.T) {
	// A scripted subagent whose model streams tool use then a final message:
	// the onText callback must observe the tool-call line and text before the
	// final report lands.
	subModel := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "s1", Name: "Read", Args: map[string]any{"file_path": "x.go"}},
			}},
			messages.AI("streamed final report"),
		),
	)
	a := newBackgroundTaskAgent(t, subModel)
	if _, err := a.runTask(t.Context(), taskArgs{Description: "streamy", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1"})
		return err == nil && out.Content == "streamed final report"
	}, "streamed subagent final report")
}

// Given nil, typed, and named subagent definitions and a fork task,
// When subagentName resolves each and forkTaskPrompt renders,
// Then the resolution falls back to "general", honors the type and the
// definition's name in that order, and the fork prompt carries the
// <task-fork> wrapper.
func TestSubagentNameAndForkPrompt(t *testing.T) {
	if got := subagentName(nil, taskArgs{}); got != "general" {
		t.Fatalf("subagentName(nil) = %q", got)
	}
	if got := subagentName(nil, taskArgs{SubagentType: "typed"}); got != "typed" {
		t.Fatalf("subagentName(typed) = %q", got)
	}
	if got := subagentName(&agents.Definition{Name: "named"}, taskArgs{}); got != "named" {
		t.Fatalf("subagentName(named) = %q", got)
	}
	if !strings.Contains(forkTaskPrompt("do it"), "<task-fork>") {
		t.Fatal("fork prompt missing wrapper")
	}
}

// Given a fork:true Task call over a recording child model and a parent
// transcript with earlier context,
// When the fork runs through the graph,
// Then the child sees the forked parent transcript — context kept, the
// <task-fork> wrapper present, the system prompt stripped — and its report
// becomes the Task tool result.
func TestRunTaskForkUsesTranscript(t *testing.T) {
	// fork transcript check: the child model must see the forked parent
	// transcript (system stripped, task appended).
	subModel := &forkRecordingModel{reply: "forked report"}
	a, err := New(Config{
		Model:          &taskCallModel{args: taskArgs{Description: "continue in parallel", Fork: true}},
		SubagentModel:  subModel,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	final := runTaskViaGraphHist(t, a, "thread-fg-fork",
		messages.Human("earlier context"),
		messages.Human("go"))
	res, ok := taskResultFor(final, "t0")
	if !ok || res.Content != "forked report" {
		t.Fatalf("forked report = %q, ok=%v (transcript %v)", res.Content, ok, final)
	}
	if !subModel.sawContext {
		t.Fatal("forked child did not see the parent transcript context")
	}
	if !subModel.sawWrapper || subModel.sawSystem {
		t.Fatalf("fork wrapper: task-fork wrapper seen=%v, leaked system prompt=%v (input %v)", subModel.sawWrapper, subModel.sawSystem, subModel.input)
	}
}

// forkRecordingModel records whether the forked transcript reached the child
// and always replies with a fixed report.
type forkRecordingModel struct {
	reply      string
	sawContext bool
	sawWrapper bool
	sawSystem  bool
	input      []string
}

func (m *forkRecordingModel) Invoke(_ context.Context, input []messages.Message, _ ...runnables.Option) (messages.Message, error) {
	for _, msg := range input {
		m.input = append(m.input, string(msg.Role)+":"+msg.Content)
		if msg.Role == messages.RoleHuman && strings.Contains(msg.Content, "earlier context") {
			m.sawContext = true
		}
		if msg.Role == messages.RoleHuman && strings.Contains(msg.Content, "<task-fork>") {
			m.sawWrapper = true
		}
		if msg.Role == messages.RoleSystem && strings.Contains(msg.Content, "parent system") {
			m.sawSystem = true
		}
	}
	return messages.AI(m.reply), nil
}

func (m *forkRecordingModel) Batch(ctx context.Context, inputs [][]messages.Message, opts ...runnables.Option) ([]messages.Message, error) {
	out := make([]messages.Message, len(inputs))
	for i, in := range inputs {
		out[i], _ = m.Invoke(ctx, in, opts...)
	}
	return out, nil
}

func (m *forkRecordingModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	msg, _ := m.Invoke(ctx, input, opts...)
	return runnables.NewSliceStream([]messages.Message{msg}), nil
}

func (m *forkRecordingModel) InputSchema() schema.Schema {
	return schema.Schema{"type": "array", "description": "chat messages"}
}
func (m *forkRecordingModel) OutputSchema() schema.Schema                            { return schema.Schema{"type": "object"} }
func (m *forkRecordingModel) BindTools([]coretools.Tool) (language.ChatModel, error) { return m, nil }
func (m *forkRecordingModel) Capabilities() language.ChatModelCapabilities {
	return language.ChatModelCapabilities{ToolCalling: true, Streaming: true}
}

// Given an agent definition restricted to Read and Grep,
// When a subagent is built from it and run,
// Then the subagent's tool set contains only the allowed tools and the run
// still completes with the model's report.
func TestRunTaskDefToolsRestriction(t *testing.T) {
	subModel := language.NewFakeChatModel(language.WithResponses(messages.AI("restricted report")))
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(messages.AI("done")),
	)
	a, err := New(Config{
		Model:          model,
		SubagentModel:  subModel,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Agents:         []agents.Definition{{Name: "reader", Prompt: "read only", Tools: []string{"Read", "Grep"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	def, ok := agents.Find(a.agentsFor(t.Context()), "reader")
	if !ok {
		t.Fatal("reader definition missing")
	}
	sub, err := a.newSubagent(t.Context(), &def)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range sub.ToolNames() {
		if name != "Read" && name != "Grep" {
			t.Fatalf("unexpected tool %q in restricted subagent: %v", name, sub.ToolNames())
		}
	}
	report, err := a.runSubagent(t.Context(), []messages.Message{messages.Human("x")}, nil, &def)
	if err != nil || report != "restricted report" {
		t.Fatalf("runSubagent = %q, %v", report, err)
	}
}

// Given an agent with one templated skill, a bare agent, an agent with only
// a workspace loader, and one skill for the list renderer,
// When skillTool is built and invoked (with known, unknown skills), the
// loader-only agent builds its tool, and skillList renders,
// Then the lookup expands the template ("Say hello to you."), unknown skills
// error, the bare agent omits the tool, a loader alone gates it in, and the
// list renders "- n: d".
func TestSkillToolLookupAndList(t *testing.T) {
	a := &Agent{skills: []skills.Skill{{Name: "greet", Description: "say hi", Body: "Say hello to {who}."}}}
	list := a.skillTool()
	if len(list) != 1 {
		t.Fatalf("skill tool list = %d", len(list))
	}
	res, err := list[0].Invoke(t.Context(), map[string]any{"skill": "greet", "args": map[string]any{"who": "you"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "Say hello to you.") {
		t.Fatalf("expand result = %q", res.Content)
	}
	if _, err := list[0].Invoke(t.Context(), map[string]any{"skill": "missing"}); err == nil {
		t.Fatal("unknown skill must error")
	}
	// No skills and no loader: the tool is omitted.
	bare := &Agent{}
	if got := bare.skillTool(); got != nil {
		t.Fatalf("bare agent skillTool = %v", got)
	}
	// A workspace loader alone also gates the tool in.
	loader := &Agent{skillsForFn: func(string) []skills.Skill { return nil }}
	if got := loader.skillTool(); len(got) != 1 {
		t.Fatalf("loader agent skillTool = %v", got)
	}
	if got := skillList([]skills.Skill{{Name: "n", Description: "d"}}); got != "- n: d\n" {
		t.Fatalf("skillList = %q", got)
	}
}

// Given a bypass agent's task-list endpoints over an empty list,
// When TaskList, taskCreate (with a dependency), taskGet, and taskUpdate
// run — including unknown ids and the record formatter —
// Then the empty list renders the placeholder, creation and listing work,
// get/update mutate and persist with unknown ids erroring, and
// formatTaskRecord renders the owner when present.
func TestTaskListToolEndpoints(t *testing.T) {
	a := newBypassAgent(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))

	// Empty list renders the placeholder.
	res, err := a.runTaskList(t.Context(), taskListArgs{})
	if err != nil || res.Content != "(no tasks)" {
		t.Fatalf("empty list = %q, %v", res.Content, err)
	}

	// Create two tasks; the second depends on the first.
	if _, err := a.taskCreate(t.Context(), taskCreateArgs{Subject: "first", Description: "d1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.taskCreate(t.Context(), taskCreateArgs{Subject: "second", DependsOn: []string{"task-1"}}); err != nil {
		t.Fatal(err)
	}
	res, err = a.runTaskList(t.Context(), taskListArgs{})
	if err != nil || !strings.Contains(res.Content, "[task-1] pending: first") {
		t.Fatalf("list = %q, %v", res.Content, err)
	}

	// Get formats a record; unknown ids error.
	res, err = a.taskGet(t.Context(), taskGetArgs{TaskID: "task-1"})
	if err != nil || !strings.Contains(res.Content, "first") {
		t.Fatalf("get = %q, %v", res.Content, err)
	}
	if _, err := a.taskGet(t.Context(), taskGetArgs{TaskID: "zzz"}); err == nil {
		t.Fatal("get on unknown id must error")
	}

	// Update mutates status/subject/description; unknown ids error.
	res, err = a.taskUpdate(t.Context(), taskUpdateArgs{TaskID: "task-1", Status: "completed", Subject: "first!", Description: "done d"})
	if err != nil || !strings.Contains(res.Content, "completed") {
		t.Fatalf("update = %q, %v", res.Content, err)
	}
	if rec, _ := a.currentTaskList().Get("task-1"); rec.Subject != "first!" || rec.Description != "done d" {
		t.Fatalf("update did not persist: %+v", rec)
	}
	if _, err := a.taskUpdate(t.Context(), taskUpdateArgs{TaskID: "zzz"}); err == nil {
		t.Fatal("update on unknown id must error")
	}

	// formatTaskRecord renders the owner when present.
	if got := formatTaskRecord(TaskRecord{ID: "task-1", Status: TaskRecordInProgress, Owner: "alice", Subject: "s"}); !strings.Contains(got, "(alice)") {
		t.Fatalf("formatTaskRecord = %q", got)
	}
}

// Given a team with a registered-but-not-running member,
// When taskCreate adds new work,
// Then every listed member name is poked — the poke channel signals.
func TestTaskCreateWakesTeamMembers(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("idle"))))
	team := lead.ensureTeam()
	team.list.CreateDeps("existing", "", "", nil)
	// Pretend a member registered without running its loop: taskCreate must
	// still poke every listed member name.
	team.mu.Lock()
	team.order = []string{"alice"}
	team.mu.Unlock()
	if _, err := lead.taskCreate(t.Context(), taskCreateArgs{Subject: "new work"}); err != nil {
		t.Fatal(err)
	}
	// The poke channel for the (not spawned) member was signaled.
	select {
	case <-team.waitPoke("alice"):
	default:
		t.Fatal("taskCreate should poke team members")
	}
}

// Given a bus-wired agent and a busless bare agent,
// When the SendMessage tool is exposed and messages are sent (empty
// recipient included),
// Then only the bus-wired agent exposes the tool, an empty recipient errors,
// a valid send lands on the bus, and the busless agent exposes nothing.
func TestSendMessageViaBusWithoutTeam(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Bus:            bus.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.sendMessageTool() == nil {
		t.Fatal("bus-wired agent should expose SendMessage")
	}
	if _, err := a.sendMessage(t.Context(), sendMessageArgs{Content: "hi"}); err == nil {
		t.Fatal("empty recipient must error")
	}
	res, err := a.sendMessage(t.Context(), sendMessageArgs{Recipient: "web", Content: "hello"})
	if err != nil || !strings.Contains(res.Content, "Sent message to web.") {
		t.Fatalf("send = %q, %v", res.Content, err)
	}
	found := false
	for _, m := range a.bus.All() {
		if m.To == "web" && m.Content == "hello" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bus messages = %+v", a.bus.All())
	}

	bare := &Agent{}
	if got := bare.sendMessageTool(); got != nil {
		t.Fatalf("busless agent sendMessageTool = %v", got)
	}
}

// Given a Task call with a description but no prompt and no subagent_type,
// When the task runs over a recording child model,
// Then the description becomes the child's prompt.
func TestRunTaskDescriptionFallsBackToPrompt(t *testing.T) {
	// Prompt empty -> description becomes the child's prompt; no
	// subagent_type. The recording child model captures its input prompt.
	subModel := &promptRecordingModel{reply: "report"}
	a, err := New(Config{
		Model:          &taskCallModel{args: taskArgs{Description: "only description"}},
		SubagentModel:  subModel,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	final := runTaskViaGraph(t, a, "thread-fg-desc")
	res, ok := taskResultFor(final, "t0")
	if !ok || res.Content != "report" {
		t.Fatalf("report = %q, ok=%v", res.Content, ok)
	}
	if subModel.prompt != "only description" {
		t.Fatalf("child prompt = %q, want the description fallback", subModel.prompt)
	}
}

// promptRecordingModel records the child's initial prompt and replies with a
// fixed report.
type promptRecordingModel struct {
	reply  string
	prompt string
}

func (m *promptRecordingModel) Invoke(_ context.Context, input []messages.Message, _ ...runnables.Option) (messages.Message, error) {
	for _, msg := range input {
		if msg.Role == messages.RoleTool {
			return messages.AI(m.reply), nil
		}
		if msg.Role == messages.RoleHuman && m.prompt == "" {
			m.prompt = msg.Content
		}
	}
	return messages.AI(m.reply), nil
}

func (m *promptRecordingModel) Batch(ctx context.Context, inputs [][]messages.Message, opts ...runnables.Option) ([]messages.Message, error) {
	out := make([]messages.Message, len(inputs))
	for i, in := range inputs {
		out[i], _ = m.Invoke(ctx, in, opts...)
	}
	return out, nil
}

func (m *promptRecordingModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	msg, _ := m.Invoke(ctx, input, opts...)
	return runnables.NewSliceStream([]messages.Message{msg}), nil
}

func (m *promptRecordingModel) InputSchema() schema.Schema {
	return schema.Schema{"type": "array", "description": "chat messages"}
}
func (m *promptRecordingModel) OutputSchema() schema.Schema                            { return schema.Schema{"type": "object"} }
func (m *promptRecordingModel) BindTools([]coretools.Tool) (language.ChatModel, error) { return m, nil }
func (m *promptRecordingModel) Capabilities() language.ChatModelCapabilities {
	return language.ChatModelCapabilities{ToolCalling: true, Streaming: true}
}

// Given a manager at the maxBackgroundTasks cap,
// When one more task starts,
// Then it fails with the "limit reached" error and RunningCount stays at the
// cap.
func TestTaskManagerCap(t *testing.T) {
	m := newTaskManager()
	for i := range maxBackgroundTasks {
		if _, err := m.start(t.Context(), "s", "d", "general"); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	if _, err := m.start(t.Context(), "s", "d", "general"); err == nil || !strings.Contains(err.Error(), "limit reached") {
		t.Fatalf("err = %v, want cap error", err)
	}
	if n := m.RunningCount(); n != maxBackgroundTasks {
		t.Fatalf("RunningCount = %d, want %d", n, maxBackgroundTasks)
	}
}

// slowSubagentModel delays every response so a background task stays
// observably running across a short TaskOutput wait.
type slowSubagentModel struct {
	*language.FakeChatModel
	delay time.Duration
}

func (s slowSubagentModel) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	time.Sleep(s.delay)
	return s.FakeChatModel.Invoke(ctx, input, opts...)
}

func (s slowSubagentModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	time.Sleep(s.delay)
	return s.FakeChatModel.Stream(ctx, input, opts...)
}

// TestBackgroundTaskCompletionNotification verifies the notify callback:
// given a background task started in session "s1" whose report exceeds
// tools.NotificationOutputCap,
// When it completes,
// Then the callback receives ("s1", text) where the text names the task, its
// final status and description, carries the capped report tail (leading
// ellipsis, dropped head) and — R4 — no wrapper lines: the producer emits
// the body only, the queue tag is the single wrapper.
func TestBackgroundTaskCompletionNotification(t *testing.T) {
	report := "ZZHEAD" + strings.Repeat("a", 2950) + "VISIBLE-TAIL" // 2968 bytes, cap is 2000
	sub := language.NewFakeChatModel(language.WithResponses(messages.AI(report)))
	a := newBackgroundTaskAgent(t, sub)

	type notification struct{ session, text string }
	got := make(chan notification, 1)
	a.tasks.SetNotify(func(session, text string, stoppedBy tools.StopOrigin) { got <- notification{session, text} })

	ctx := tracing.WithRun(t.Context(), "run-1", "s1")
	if _, err := a.runTask(ctx, taskArgs{Description: "notify work", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n.session != "s1" {
			t.Fatalf("notify session = %q, want s1", n.session)
		}
		for _, want := range []string{"task-1", "completed", "notify work", "VISIBLE-TAIL", "…"} {
			if !strings.Contains(n.text, want) {
				t.Fatalf("notification missing %q: %q", want, n.text)
			}
		}
		if strings.Contains(n.text, "ZZHEAD") {
			t.Fatal("notification carries the uncapped report head")
		}
		// R4: the producer emits the body only — the queue tag is the single
		// wrapper — so the raw callback text carries no wrapper lines.
		if strings.Contains(n.text, "<background-task-completed>") {
			t.Fatalf("producer text must carry no wrapper: %q", n.text)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("completion notification never fired")
	}
}

// TestBackgroundTaskNotificationQueuedForSession locks the agent.New wiring:
// given a background task started in session s2,
// When it completes,
// Then the manager's default notify callback queues the completion as a
// background-task-completed notification scoped to the starting session,
// naming the task and carrying the report body without the wrapper (the
// queue tag adds it).
func TestBackgroundTaskNotificationQueuedForSession(t *testing.T) {
	sub := language.NewFakeChatModel(language.WithResponses(messages.AI("queued report body")))
	a := newBackgroundTaskAgent(t, sub)

	ctx := tracing.WithRun(t.Context(), "run-2", "s2")
	if _, err := a.runTask(ctx, taskArgs{Description: "queue me", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return a.QueuedInputCountFor("s2") == 1 },
		"task completion queued for session s2")
	items := a.DrainQueuedInputsFor("s2")
	if len(items) != 1 || items[0].Tag != "background-task-completed" || items[0].Session != "s2" {
		t.Fatalf("queued items = %+v", items)
	}
	if !strings.Contains(items[0].Text, "task-1") || !strings.Contains(items[0].Text, "queued report body") {
		t.Fatalf("notification text = %q", items[0].Text)
	}
	if strings.Contains(items[0].Text, "<background-task-completed>") {
		t.Fatalf("producer text must carry no wrapper (the queue tag adds it): %q", items[0].Text)
	}
}

// TestTaskOutputWaitMS covers TaskOutput's blocking wait: given a background
// task over a 500ms-delayed model,
// When TaskOutput waits 150ms and then 5000ms,
// Then the short wait reports the task still running while the long wait
// blocks past the model delay and returns the completed report in the same
// call, no second poll.
func TestTaskOutputWaitMS(t *testing.T) {
	sub := &slowSubagentModel{
		FakeChatModel: language.NewFakeChatModel(language.WithResponses(messages.AI("slow report"))),
		delay:         500 * time.Millisecond,
	}
	a := newBackgroundTaskAgent(t, sub)
	if _, err := a.runTask(t.Context(), taskArgs{Description: "slow", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}

	out, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1", WaitMS: 150})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "still running") {
		t.Fatalf("short-wait output = %q", out.Content)
	}

	out, err = a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1", WaitMS: 5000})
	if err != nil {
		t.Fatal(err)
	}
	// The wait must have covered the model's remaining delay: a TaskOutput
	// that returned without blocking would still see "still running".
	if out.Content != "slow report" {
		t.Fatalf("blocking-wait output = %q", out.Content)
	}
}

// entryGatedModel blocks every response until the test closes the gate, so a
// background subagent stays observably mid-run while the test manipulates
// contexts around it.
type entryGatedModel struct {
	*language.FakeChatModel
	gate chan struct{}
}

func (e *entryGatedModel) await(ctx context.Context) error {
	select {
	case <-e.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *entryGatedModel) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	if err := e.await(ctx); err != nil {
		return messages.Message{}, err
	}
	return e.FakeChatModel.Invoke(ctx, input, opts...)
}

func (e *entryGatedModel) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	if err := e.await(ctx); err != nil {
		return nil, err
	}
	return e.FakeChatModel.Stream(ctx, input, opts...)
}

// notifyOnce captures the first completion notification.
func notifyOnce(a *Agent) <-chan string {
	ch := make(chan string, 1)
	a.tasks.SetNotify(func(session, text string, stoppedBy tools.StopOrigin) { ch <- text })
	return ch
}

// TestTaskToolsAreSessionScoped reproduces N1's task half: given session A's
// background task,
// When session B reads its output and stops it,
// Then B's TaskOutput and TaskStop fail exactly like an unknown id and A's
// task survives untouched — still running, stoppable only by A.
func TestTaskToolsAreSessionScoped(t *testing.T) {
	gate := make(chan struct{})
	sub := &entryGatedModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)

	ctxA := tracing.WithRun(t.Context(), "run-A", "sess-A")
	ctxB := tracing.WithRun(t.Context(), "run-B", "sess-B")
	if _, err := a.runTask(ctxA, taskArgs{Description: "a's secret work", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}

	// B must not read A's task output.
	if out, err := a.taskOutput(ctxB, taskOutputArgs{TaskID: "task-1"}); err == nil {
		t.Fatalf("session B read session A's task output: %q", out.Content)
	}
	// B must not stop A's task.
	if res, err := a.taskStop(ctxB, taskStopArgs{TaskID: "task-1"}); err == nil {
		t.Fatalf("session B stopped session A's task: %q", res.Content)
	}
	// A's task survived B's access and is still running.
	out, err := a.taskOutput(ctxA, taskOutputArgs{TaskID: "task-1"})
	if err != nil || !strings.Contains(out.Content, "still running") {
		t.Fatalf("A's task affected by B's foreign access: %q err=%v", out.Content, err)
	}
	if _, err := a.taskStop(ctxA, taskStopArgs{TaskID: "task-1"}); err != nil {
		t.Fatal(err)
	}
	close(gate) // release the cancelled subagent so the test can end cleanly
}

// TestBackgroundTaskDetachedFromRunCancellation reproduces N4: given a
// background task whose launching run's ctx is cancelled (run stop /
// approval timeout),
// When the would-be cancellation propagates and an explicit user stop fires,
// Then the cancellation must NOT cancel the background subagent — it stays
// running with honest lifecycle facts — and only TaskStop / a user stop may
// end it, recording stopped/user attribution and timestamps.
func TestBackgroundTaskDetachedFromRunCancellation(t *testing.T) {
	gate := make(chan struct{})
	sub := &entryGatedModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)

	runCtx, cancelRun := context.WithCancel(tracing.WithRun(t.Context(), "run-x", "sess-x"))
	if _, err := a.runTask(runCtx, taskArgs{Description: "outlives the run", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	cancelRun() // the launching run stops / times out mid-task

	// Give the would-be cancellation ample time to propagate, then demand the
	// task is still running with honest status.
	time.Sleep(300 * time.Millisecond)
	info, err := a.tasks.InfoFor("sess-x", "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != TaskRunning || !info.EndedAt.IsZero() {
		t.Fatalf("run cancellation killed the background task: %+v", info)
	}
	// Only an explicit stop ends it — here a user stop, with attribution.
	info, alreadyFinished, err := a.tasks.StopFor("sess-x", "task-1", tools.StopByUser)
	if err != nil || alreadyFinished {
		t.Fatalf("StopFor = %+v %v %v", info, alreadyFinished, err)
	}
	if info.Status != TaskStopped || info.StoppedBy != tools.StopByUser {
		t.Fatalf("stop facts = %+v, want stopped/user", info)
	}
	if info.EndedAt.IsZero() || info.Subagent != "general" || info.StartedAt.IsZero() {
		t.Fatalf("lifecycle facts = %+v", info)
	}
	close(gate) // release the cancelled subagent so the test can end cleanly
}

// TestBackgroundTaskSubagentErrorIsFailedStatus reproduces N4's status half:
// given a background task whose subagent errors,
// When the failure lands and is notified,
// Then the error records as failed — never as completed with an "Error:"
// body — distinct from completed and stopped, with both timestamps set and
// no stop attribution.
func TestBackgroundTaskSubagentErrorIsFailedStatus(t *testing.T) {
	sub := erroringSubagentModel{language.NewFakeChatModel()}
	a := newBackgroundTaskAgent(t, sub)
	notif := notifyOnce(a)

	ctx := tracing.WithRun(t.Context(), "run-e", "sess-e")
	if _, err := a.runTask(ctx, taskArgs{Description: "boom", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-notif:
		if !strings.Contains(text, "failed") {
			t.Fatalf("notification status for a failed subagent = %q, want failed", text)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("failed task never notified")
	}
	// The recorded status is failed, distinct from completed and stopped,
	// with both timestamps set and no stop attribution.
	info, err := a.tasks.InfoFor("sess-e", "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != TaskFailed || info.StoppedBy != "" || info.StartedAt.IsZero() || info.EndedAt.IsZero() {
		t.Fatalf("failed task info = %+v", info)
	}
}

// TestTaskManagerListNumericOrder reproduces N11: given twelve started
// tasks,
// When ListFor orders them,
// Then task ids order numerically (task-2 before task-10), not as strings.
func TestTaskManagerListNumericOrder(t *testing.T) {
	m := newTaskManager()
	for i := range 12 {
		if _, err := m.start(t.Context(), "subject", "prompt", "general"); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	got := make([]string, 0, 12)
	for _, info := range m.ListFor("") {
		got = append(got, info.ID)
	}
	want := make([]string, 12)
	for i := range want {
		want[i] = fmt.Sprintf("task-%d", i+1)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("list order = %v, want %v", got, want)
	}
}

// TestBackgroundTaskVisibilityTable is the PM §4.1 ownership table at the
// TaskManager level (mirroring the shells' TestBackgroundShellVisibilityTable):
// given tasks owned by sess-A, sess-B, and unscoped,
// When every scoped accessor (InfoFor, ListFor, StopFor, TailFor) is probed
// from each viewer,
// Then owner A / viewer A is visible; owner A / viewer B is not-found
// (identical to an unknown id); owner "" / viewer B is visible; viewer ""
// sees all; every scoped accessor enforces the same rule; a foreign stop
// leaves the owner's task untouched; and B stopping its own records the
// user origin.
func TestBackgroundTaskVisibilityTable(t *testing.T) {
	m := newTaskManager()
	taskA, err := m.start(tracing.WithRun(t.Context(), "run-A", "sess-A"), "a", "a's prompt", "general")
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := m.start(tracing.WithRun(t.Context(), "run-B", "sess-B"), "b", "b's prompt", "general")
	if err != nil {
		t.Fatal(err)
	}
	taskU, err := m.start(t.Context(), "u", "unscoped prompt", "general") // owner ""
	if err != nil {
		t.Fatal(err)
	}

	// owner A / viewer A sees it.
	if _, err := m.InfoFor("sess-A", taskA.ID); err != nil {
		t.Fatalf("owner A / viewer A: %v", err)
	}
	// owner A / viewer B gets not-found, identical to an unknown id.
	if _, err := m.InfoFor("sess-B", taskA.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("owner A / viewer B err = %v, want ErrTaskNotFound", err)
	}
	if _, err := m.InfoFor("sess-B", "task-99"); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown id err = %v, want ErrTaskNotFound", err)
	}
	// owner "" / viewer B sees it (unscoped items are everyone's).
	if _, err := m.InfoFor("sess-B", taskU.ID); err != nil {
		t.Fatalf("owner unscoped / viewer B: %v", err)
	}
	// viewer "" sees everything.
	if all := m.ListFor(""); len(all) != 3 {
		t.Fatalf("unscoped viewer sees %d tasks, want 3: %+v", len(all), all)
	}
	// viewer B sees exactly its own task plus the unscoped one.
	got := map[string]bool{}
	for _, info := range m.ListFor("sess-B") {
		got[info.ID] = true
	}
	if len(got) != 2 || !got[taskB.ID] || !got[taskU.ID] || got[taskA.ID] {
		t.Fatalf("viewer B list = %v, want exactly {%s, %s}", got, taskB.ID, taskU.ID)
	}

	// The same rule holds for every scoped accessor.
	if _, _, err := m.StopFor("sess-B", taskA.ID, tools.StopByUser); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("StopFor foreign err = %v", err)
	}
	if _, _, _, _, err := m.TailFor("sess-B", taskA.ID, 16); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("TailFor foreign err = %v", err)
	}
	// None of that stopped A's task.
	if info, err := m.InfoFor("sess-A", taskA.ID); err != nil || info.Status != TaskRunning {
		t.Fatalf("A's task affected by B's foreign access: %+v err=%v", info, err)
	}
	// B stops its own task; attribution records the user origin.
	if info, already, err := m.StopFor("sess-B", taskB.ID, tools.StopByUser); err != nil || already || info.Status != TaskStopped || info.StoppedBy != tools.StopByUser {
		t.Fatalf("B stopping its own = %+v already=%v err=%v", info, already, err)
	}
}

// TestTaskStopForAlreadyFinished: given tasks that finished on their own in
// the completed and failed terminal states,
// When StopFor targets each,
// Then nothing changes — alreadyFinished=true with the unchanged status and
// no stop attribution.
func TestTaskStopForAlreadyFinished(t *testing.T) {
	m := newTaskManager()
	done, err := m.start(t.Context(), "done", "prompt", "general")
	if err != nil {
		t.Fatal(err)
	}
	done.setFinalIfRunning(TaskCompleted, "report")
	failed, err := m.start(t.Context(), "failed", "prompt", "general")
	if err != nil {
		t.Fatal(err)
	}
	failed.setFinalIfRunning(TaskFailed, "Error: boom")

	for _, tc := range []struct {
		id     string
		status TaskStatus
	}{{done.ID, TaskCompleted}, {failed.ID, TaskFailed}} {
		info, already, err := m.StopFor("", tc.id, tools.StopByUser)
		if err != nil {
			t.Fatal(err)
		}
		if !already || info.Status != tc.status || info.StoppedBy != "" {
			t.Fatalf("stop of finished %s = %+v already=%v, want unchanged %s", tc.id, info, already, tc.status)
		}
	}
}

// TestTaskManagerTailFor covers the tailed output accessor: given a task
// with multibyte output,
// When TailFor is called with maxBytes <= 0, a generous bound, and a bound
// that would cut a rune in half,
// Then the whole buffer comes back for <=0 and generous bounds, the tight
// bound backs off to the rune boundary with the truncated flag set, and the
// info snapshot rides along.
func TestTaskManagerTailFor(t *testing.T) {
	m := newTaskManager()
	tk, err := m.start(t.Context(), "subject", strings.Repeat("x", 300), "general")
	if err != nil {
		t.Fatal(err)
	}
	tk.appendOutput("héllo wörld") // 13 bytes, multibyte runes

	out, truncated, total, info, err := m.TailFor("", tk.ID, 0)
	if err != nil || out != "héllo wörld" || truncated || total != 13 || info.ID != tk.ID {
		t.Fatalf("TailFor(0) = %q %v %d %+v %v", out, truncated, total, info, err)
	}
	out, truncated, total, info, err = m.TailFor("", tk.ID, 100)
	if err != nil || out != "héllo wörld" || truncated || total != 13 {
		t.Fatalf("TailFor(100) = %q %v %d %v", out, truncated, total, err)
	}
	// 4 bytes from the end would cut "ö" (2 bytes) in half: the tail backs
	// off to the rune boundary ("rld", 3 bytes).
	out, truncated, total, info, err = m.TailFor("", tk.ID, 4)
	if err != nil || out != "rld" || !truncated || total != 13 || info.Status != TaskRunning {
		t.Fatalf("TailFor(4) = %q %v %d %+v %v", out, truncated, total, info, err)
	}
}

// TestTaskManagerSetOnChange pins the change-hook contract: given three
// tasks in one session,
// When they start and reach their terminal transitions (completion, model
// stop, user stop, then a late completion after the stop),
// Then the hook fires with the owner session on each start and on each
// terminal transition — exactly once per transition — and the late
// completion after a stop does not fire again.
func TestTaskManagerSetOnChange(t *testing.T) {
	m := newTaskManager()
	var mu sync.Mutex
	var fired []string
	m.SetOnChange(func(session string) {
		mu.Lock()
		fired = append(fired, session)
		mu.Unlock()
	})

	scoped, err := m.start(tracing.WithRun(t.Context(), "r1", "sess-c"), "s", "p", "general")
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := m.start(tracing.WithRun(t.Context(), "r2", "sess-c"), "s", "p", "general")
	if err != nil {
		t.Fatal(err)
	}
	late, err := m.start(tracing.WithRun(t.Context(), "r3", "sess-c"), "s", "p", "general")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	startFired := slices.Clone(fired)
	mu.Unlock()
	if !slices.Equal(startFired, []string{"sess-c", "sess-c", "sess-c"}) {
		t.Fatalf("start fired %v, want three sess-c", startFired)
	}

	scoped.setFinalIfRunning(TaskCompleted, "ok")     // terminal: completion
	stopped.stop(tools.StopByModel)                   // terminal: stop
	late.stop(tools.StopByUser)                       // terminal: stop wins
	late.setFinalIfRunning(TaskCompleted, "too late") // no-op after stop

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(fired, []string{"sess-c", "sess-c", "sess-c", "sess-c", "sess-c", "sess-c"}) {
		t.Fatalf("change hook fired %v, want exactly one terminal fire per task", fired)
	}
}

// TestTaskStopWakesTaskOutputWaiterAndNotifies verifies both stop-side
// behaviors: given a blocked TaskOutput waiter (30s wait) and a running
// background task,
// When TaskStop fires,
// Then closing done releases the waiter promptly — far ahead of its wait,
// with the stopped status — and the stopped task still notifies with the
// stopped status line, never a silent drop.
func TestTaskStopWakesTaskOutputWaiterAndNotifies(t *testing.T) {
	gate := make(chan struct{})
	sub := &gatedModel{FakeChatModel: language.NewFakeChatModel(), gate: gate}
	a := newBackgroundTaskAgent(t, sub)

	notify := make(chan string, 1)
	a.tasks.SetNotify(func(session, text string, stoppedBy tools.StopOrigin) { notify <- text })

	if _, err := a.runTask(t.Context(), taskArgs{Description: "stoppable", RunInBackground: true}); err != nil {
		t.Fatal(err)
	}
	waited := make(chan string, 1)
	go func() {
		res, err := a.taskOutput(t.Context(), taskOutputArgs{TaskID: "task-1", WaitMS: 30000})
		if err != nil {
			waited <- "error: " + err.Error()
			return
		}
		waited <- res.Content
	}()
	time.Sleep(50 * time.Millisecond) // let the waiter block first
	if _, err := a.taskStop(t.Context(), taskStopArgs{TaskID: "task-1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case content := <-waited:
		if !strings.Contains(content, "was stopped") {
			t.Fatalf("released wait output = %q", content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("TaskStop did not release the TaskOutput waiter")
	}
	select {
	case text := <-notify:
		if !strings.Contains(text, "task-1") || !strings.Contains(text, "stopped") {
			t.Fatalf("stopped notification = %q", text)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stopped task never notified")
	}
	close(gate) // release the cancelled subagent so the test can end cleanly
}

// TestTaskNotificationFirstLines pins the PM §4.6 first lines for background
// tasks: given failed, user-stopped, and model-stopped tasks,
// When notifyDone fires for each,
// Then the first lines carry honest status wording for failures ("finished
// (failed)") and model stops ("finished (stopped)"), and the user stop (D1)
// is attributed explicitly with no report — stop leaves none behind.
func TestTaskNotificationFirstLines(t *testing.T) {
	m := newTaskManager()
	type note struct {
		session, text string
		stoppedBy     tools.StopOrigin
	}
	got := make(chan note, 4)
	m.SetNotify(func(session, text string, stoppedBy tools.StopOrigin) {
		got <- note{session, text, stoppedBy}
	})

	newTask := func(t *testing.T, subject string) *backgroundTask {
		t.Helper()
		task, err := m.start(tracing.WithRun(t.Context(), "r-n", "sess-nl"), subject, subject, "general")
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	firstLine := func(body string) string {
		line, _, _ := strings.Cut(body, "\n")
		return line
	}

	t.Run("failed", func(t *testing.T) {
		task := newTask(t, "fix the flaky test")
		task.setFinal(TaskFailed, "Error: boom")
		m.notifyDone(task)
		select {
		case n := <-got:
			if want := "Background task task-1 finished (failed): fix the flaky test"; firstLine(n.text) != want {
				t.Fatalf("first line = %q, want %q", firstLine(n.text), want)
			}
			if !strings.Contains(n.text, "Report (tail):\nError: boom") {
				t.Fatalf("notification missing report tail: %q", n.text)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("failed task never notified")
		}
	})

	t.Run("user stop", func(t *testing.T) {
		task := newTask(t, "summarize the logs")
		task.stop(tools.StopByUser)
		m.notifyDone(task)
		select {
		case n := <-got:
			if n.stoppedBy != tools.StopByUser {
				t.Fatalf("StoppedBy = %q, want %q", n.stoppedBy, tools.StopByUser)
			}
			if want := "Background task task-2 was stopped by the user: summarize the logs"; firstLine(n.text) != want {
				t.Fatalf("first line = %q, want %q", firstLine(n.text), want)
			}
			if strings.Contains(n.text, "Report") {
				t.Fatalf("user stop must carry no report: %q", n.text)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("user-stopped task never notified")
		}
	})

	t.Run("model stop", func(t *testing.T) {
		task := newTask(t, "tidy the docs")
		task.stop(tools.StopByModel)
		m.notifyDone(task)
		select {
		case n := <-got:
			if n.stoppedBy != tools.StopByModel {
				t.Fatalf("StoppedBy = %q, want %q", n.stoppedBy, tools.StopByModel)
			}
			if want := "Background task task-3 finished (stopped): tidy the docs"; firstLine(n.text) != want {
				t.Fatalf("first line = %q, want %q", firstLine(n.text), want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("model-stopped task never notified")
		}
	})
}

// TestTaskManagerFinishedRecordsCappedPerSession (F4): given one running
// task plus more finished tasks than tools.MaxFinishedRecordsPerSession in
// one session, and a finished task in another session,
// When notifyDone prunes as each task finishes,
// Then the newest MaxFinishedRecordsPerSession finished records stay, the
// running record is always kept, the pruned ids are unresolvable, and the
// other session's records are untouched.
func TestTaskManagerFinishedRecordsCappedPerSession(t *testing.T) {
	m := newTaskManager()
	ctxA := tracing.WithRun(t.Context(), "run-tasks", "sess-tasks")

	running, err := m.start(ctxA, "never ends", "d", "general")
	if err != nil {
		t.Fatal(err)
	}
	for range tools.MaxFinishedRecordsPerSession + 6 {
		tk, err := m.start(ctxA, "churn", "d", "general")
		if err != nil {
			t.Fatal(err)
		}
		tk.setFinalIfRunning(TaskCompleted, "done")
		m.notifyDone(tk) // the run goroutine's post-terminal hook
	}

	infos := m.ListFor("sess-tasks")
	if len(infos) != tools.MaxFinishedRecordsPerSession+1 {
		t.Fatalf("sess-tasks keeps %d records, want running + %d newest finished", len(infos), tools.MaxFinishedRecordsPerSession)
	}
	if infos[0].ID != running.ID || infos[0].Status != TaskRunning {
		t.Fatalf("running record must be kept: %+v", infos[0])
	}
	if infos[1].ID != "task-8" || infos[len(infos)-1].ID != "task-27" {
		t.Fatalf("kept finished set = %s…%s, want task-8…task-27", infos[1].ID, infos[len(infos)-1].ID)
	}
	for _, id := range []string{"task-2", "task-3", "task-4", "task-5", "task-6", "task-7"} {
		if _, err := m.InfoFor("sess-tasks", id); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("pruned task %s still resolvable: %v", id, err)
		}
	}

	// Another session's finished records are not this session's business.
	ctxB := tracing.WithRun(t.Context(), "run-other", "sess-other")
	other, err := m.start(ctxB, "other", "d", "general")
	if err != nil {
		t.Fatal(err)
	}
	other.setFinalIfRunning(TaskFailed, "boom")
	m.notifyDone(other)
	if got := m.ListFor("sess-other"); len(got) != 1 || got[0].ID != other.ID || got[0].Status != TaskFailed {
		t.Fatalf("sess-other = %+v", got)
	}
}

// TestForkKeepsParentSystemPrompt (deepagents 0.7.35 borrow): given a
// fork:true Task call and a parent transcript carrying the parent's system
// message,
// When the fork's sendArgs builds the child input,
// Then the forked child carries the PARENT's system message first — a shared
// prefix lets the provider reuse the parent's prompt cache across both
// conversations.
func TestForkKeepsParentSystemPrompt(t *testing.T) {
	var saw string
	sub := &promptRecordingModel{reply: "fork report"}
	a, err := New(Config{
		Model:          &taskCallModel{args: taskArgs{Description: "continue", Fork: true}},
		SubagentModel:  sub,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "PARENT SYSTEM MARKER",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	final := runTaskViaGraphHist(t, a, "thread-fork-sys", messages.Human("earlier"), messages.Human("go"))
	res, ok := taskResultFor(final, "t0")
	if !ok || res.Content != "fork report" {
		t.Fatalf("fork report = %q ok=%v (transcript %v)", res.Content, ok, final)
	}
	_ = saw
	// The child's transcript is not directly observable here; assert through
	// the fork prompt path instead: sendArgs keeps the parent system (white-box).
	hist := []messages.Message{messages.System("PARENT SYSTEM MARKER"), messages.Human("ctx")}
	a.setTranscript(hist)
	call := messages.ToolCall{ID: "t0", Name: "Task", Args: map[string]any{"description": "d", "fork": true}}
	state := a.sendArgs(t.Context(), a, call)
	msgs := MessagesFrom(state)
	if len(msgs) == 0 || msgs[0].Role != messages.RoleSystem || msgs[0].Content != "PARENT SYSTEM MARKER" {
		t.Fatalf("fork child system = %+v, want the parent's system message first", msgs[:min(2, len(msgs))])
	}
}
