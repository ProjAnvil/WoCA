package agent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// Given a fake tool-calling model that first asks to Read agent.go and then
// answers "All done.",
// When the agent runs one Invoke turn in bypass mode,
// Then the transcript starts with the system message, ends with the AI
// answer, and carries a tool result message for the call.
func TestAgentToolLoop(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Read", Args: map[string]any{"file_path": "agent.go"}},
			}},
			messages.AI("All done."),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry("."),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		RecursionLimit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("read the file")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Role != messages.RoleSystem {
		t.Fatalf("first message should be system, got %v", out[0].Role)
	}
	last := out[len(out)-1]
	if last.Role != messages.RoleAI || last.Content != "All done." {
		t.Fatalf("last message = %+v", last)
	}

	foundTool := false
	for _, m := range out {
		if m.Role == messages.RoleTool && m.ToolCallID == "1" {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatal("expected a tool result message")
	}
}

// Given an agent in default permission mode whose model calls Write,
// When Invoke runs and the run is resumed with "y",
// Then the tool call interrupts with an ApprovalRequest carrying one Write
// ask, and the resumed run completes with the model's answer.
func TestAgentPermissionInterrupt(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("ok"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("write a file")}, "t")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok {
		t.Fatalf("interrupt value = %T (%v)", ie.Value, ie.Value)
	}
	if len(req.Asks) != 1 || req.Asks[0].ToolName != "Write" {
		t.Fatalf("interrupt asks = %+v, want one Write ask", req.Asks)
	}

	out, err := a.Resume(t.Context(), "t", "y")
	if err != nil {
		t.Fatal(err)
	}
	if out[len(out)-1].Content != "ok" {
		t.Fatalf("resumed run final = %+v", out[len(out)-1])
	}
}

// Given an agent in acceptEdits mode whose model calls Write and then
// answers,
// When Invoke runs,
// Then the Write is not interrupted and the final message is the model's
// "wrote it" reply.
func TestAgentAcceptEdits(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("wrote it"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeAcceptEdits,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("write a file")}, "t")
	if err != nil {
		t.Fatalf("acceptEdits should not interrupt on Write: %v", err)
	}
	if got := out[len(out)-1].Content; got != "wrote it" {
		t.Fatalf("final = %q", got)
	}
}

// Given a default-mode agent whose model enters plan mode, exits it with a
// plan, and answers once approved,
// When Invoke interrupts on ExitPlanMode and the run resumes with "y",
// Then the ask carries one ExitPlanMode entry with the plan text, the agent
// is still in plan mode before approval, and after resuming it has left
// plan mode and finishes with the final answer.
func TestAgentPlanMode(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "EnterPlanMode", Args: map[string]any{}},
			}},
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "2", Name: "ExitPlanMode", Args: map[string]any{"plan": "my plan"}},
			}},
			messages.AI("implementing now"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("plan a feature")}, "t")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok {
		t.Fatalf("interrupt value = %T", ie.Value)
	}
	if len(req.Asks) != 1 || req.Asks[0].ToolName != "ExitPlanMode" || req.Asks[0].Plan != "my plan" {
		t.Fatalf("interrupt asks = %+v, want one ExitPlanMode ask with the plan", req.Asks)
	}
	if !a.PlanMode() {
		t.Fatal("should still be in plan mode before approval")
	}

	state, err := a.Resume(t.Context(), "t", "y")
	if err != nil {
		t.Fatal(err)
	}
	if a.PlanMode() {
		t.Fatal("should have exited plan mode after approval")
	}
	if got := state[len(state)-1].Content; got != "implementing now" {
		t.Fatalf("final = %q", got)
	}
}

// Given a default-mode agent whose model calls AskUserQuestion with one
// question and two options,
// When Invoke interrupts and the run resumes with an AskUserAnswer,
// Then the ApprovalRequest carries the AskUserQuestion ask with the question
// text, and the resumed run completes with the model's reply.
func TestAgentAskUserQuestion(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "AskUserQuestion", Args: map[string]any{
					"questions": []map[string]any{{
						"question": "which one?",
						"options":  []map[string]any{{"label": "a"}, {"label": "b"}},
					}},
				}},
			}},
			messages.AI("thanks"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("help")}, "t")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok {
		t.Fatalf("interrupt value = %T", ie.Value)
	}
	if len(req.Asks) != 1 || req.Asks[0].ToolName != "AskUserQuestion" {
		t.Fatalf("interrupt asks = %+v, want one AskUserQuestion ask", req.Asks)
	}
	if len(req.Asks[0].Questions) != 1 || req.Asks[0].Questions[0].Question != "which one?" {
		t.Fatalf("questions = %+v", req.Asks[0].Questions)
	}

	msgs, err := a.Resume(t.Context(), "t", AskUserAnswer{Answers: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := msgs[len(msgs)-1].Content; got != "thanks" {
		t.Fatalf("final = %q", got)
	}
}

// Given an agent whose model calls Task and a subagent model reporting
// "subagent report: done",
// When Invoke delegates the work,
// Then the run finishes with "task complete" and the Task tool result
// contains the subagent's report.
func TestAgentTaskSubagent(t *testing.T) {
	subagentModel := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(messages.AI("subagent report: done")),
	)
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Task", Args: map[string]any{"description": "do a thing", "prompt": "do it"}},
			}},
			messages.AI("task complete"),
		),
	)
	a, err := New(Config{
		Model:          model,
		SubagentModel:  subagentModel,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("delegate")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := out[len(out)-1].Content; got != "task complete" {
		t.Fatalf("final = %q", got)
	}

	// The Task tool result should contain the subagent's report.
	foundReport := false
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, "subagent report: done") {
			foundReport = true
		}
	}
	if !foundReport {
		t.Fatalf("expected subagent report in tool result; got messages: %+v", out)
	}
}

// Given a bypass-mode agent with a PreToolUse hook matching Bash whose fake
// command runner denies with exit code 2,
// When the model calls Bash,
// Then the run completes without interrupting and the tool result carries
// the hook's "blocked by hook" denial.
func TestAgentPreToolUseHookDenies(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "rm -rf /"}},
			}},
			messages.AI("done"),
		),
	)
	hr := hooks.NewRunner(
		hooks.Config{PreToolUse: []hooks.Entry{{Matcher: "Bash", Hooks: []hooks.Hook{{Command: "deny"}}}}},
		"/tmp", "s1",
		hooks.WithCommandRunner(func(ctx context.Context, command, stdin, cwd string) (hooks.CommandResult, error) {
			return hooks.CommandResult{Stdout: "blocked by hook", ExitCode: 2}, nil
		}),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Hooks:          hr,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("run it")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, "blocked by hook") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected hook denial in tool result: %+v", out)
	}
}

// Given a default-mode agent configured with an allow rule for Write,
// When the model calls Write,
// Then the allow rule bypasses the default ask and the run completes.
func TestAgentPermissionRulesAllow(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("wrote"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		Permissions:    &permissions.Rules{Allow: []string{"Write"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("write")}, "t")
	if err != nil {
		t.Fatalf("allow rule should bypass the default ask: %v", err)
	}
	if got := out[len(out)-1].Content; got != "wrote" {
		t.Fatalf("final = %q", got)
	}
}

// Given a bypass-mode agent configured with a deny rule for Bash,
// When the model calls Bash,
// Then the rule denies it without interrupting and the tool result reports
// the denial.
func TestAgentPermissionRulesDeny(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "rm -rf /"}},
			}},
			messages.AI("done"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Permissions:    &permissions.Rules{Deny: []string{"Bash"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("rm")}, "t")
	if err != nil {
		t.Fatalf("deny rule should not interrupt: %v", err)
	}
	found := false
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, "denied") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected denied tool result: %+v", out)
	}
}

// Given an agent whose model calls Task with an unregistered subagent_type,
// When Invoke runs,
// Then the run completes and the tool result reports the unknown
// subagent_type instead of failing.
func TestAgentTaskUnknownSubagentType(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Task", Args: map[string]any{"description": "x", "subagent_type": "nope"}},
			}},
			messages.AI("done"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("delegate")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, `unknown subagent_type "nope"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected unknown subagent_type error: %+v", out)
	}
}

// Given a default-mode agent with a checkpoint directory whose model calls
// Write,
// When Invoke interrupts and ResumeCheckpoint approves,
// Then the checkpointed run resumes and completes with the model's answer.
func TestAgentResumeCheckpointPersists(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("ok"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		CheckpointDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("write")}, "t")
	_ = interruptFromError(t, err)

	out, err := a.ResumeCheckpoint(t.Context(), "t", "y")
	if err != nil {
		t.Fatal(err)
	}
	if got := out[len(out)-1].Content; got != "ok" {
		t.Fatalf("resumed final = %q", got)
	}
}

// Given a bypass-mode agent with a Bash denylist policy matching "rm -rf",
// When the model calls Bash with such a command,
// Then the run completes and the tool result reports blocked-by-denylist.
func TestAgentBashPolicyDeny(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Bash", Args: map[string]any{"command": "rm -rf /tmp/x"}},
			}},
			messages.AI("done"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		BashPolicy:     tools.NewCommandPolicy(nil, []string{"rm -rf"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("rm")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, "blocked by denylist") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected blocked-by-denylist tool result: %+v", out)
	}
}

// recordingModel records the input of every model call (the second-round input
// contains the tool results produced by toolsNode).
type recordingModel struct {
	*language.FakeChatModel
	mu   sync.Mutex
	seen [][]messages.Message
}

func (c *recordingModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	c.mu.Lock()
	c.seen = append(c.seen, in)
	c.mu.Unlock()
	return c.FakeChatModel.Stream(ctx, in, opts...)
}

// BindTools returns itself: the embedded FakeChatModel.BindTools returns a bare
// copy, so the recorder would be dropped when the agent rebinds tools in New.
func (c *recordingModel) BindTools([]coretools.Tool) (language.ChatModel, error) { return c, nil }

// Given a registered tool that panics and a model recording every call's
// input,
// When the agent streams a run that invokes the panicking tool (pump mode),
// Then the recover keeps the process alive and the second-round model input
// carries the panic as a structured error tool result.
func TestToolPanicBecomesErrorResult(t *testing.T) {
	panicker, err := coretools.FromFunc("Panicker", "always panics",
		func(ctx context.Context, a struct{}) (coretools.Result, error) {
			panic("boom")
		})
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(t.TempDir())
	reg.Register(panicker)
	fake := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "c1", Name: "Panicker", Args: map[string]any{}},
			}},
			messages.AI("recovered"),
		),
	)
	model := &recordingModel{FakeChatModel: fake}
	a, err := New(Config{
		Model:          model,
		Registry:       reg,
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		RecursionLimit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}

	// pump mode: see agentapi_test.go
	for _, err := range a.Stream(t.Context(), []messages.Message{messages.Human("go")}, "t") {
		if err != nil {
			t.Fatalf("stream error: %v", err)
		}
	}

	// Reaching here with the process alive proves the recover works; then
	// assert the second-round model input carries the tool result as a
	// structured error.
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.seen) < 2 {
		t.Fatalf("model called %d times, want >= 2", len(model.seen))
	}
	found := false
	for _, m := range model.seen[1] {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, `tool "Panicker" panicked: boom`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("want structured panic tool result in round-2 input: %+v", model.seen[1])
	}
}

// TestAgentTwoAsksInOneBatchConverge pins the multi-approval livelock fix:
// given one AI message carrying two permission-gated Write calls (Task 5's
// envelope; the fork's consumed-resume-prefix semantics and the old in-house
// engine misrouted the second answer onto the first gate and re-prompted
// forever),
// When Invoke surfaces ONE ApprovalRequest with both asks and Resume answers
// allow-for-x and deny-for-y in one ApprovalAnswer,
// Then each per-call decision routes to ITS call: the run converges to
// "done" with x.txt executed and y.txt permission-denied.
func TestAgentTwoAsksInOneBatchConverge(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "x"}},
				{ID: "2", Name: "Write", Args: map[string]any{"file_path": "y.txt", "content": "y"}},
			}},
			messages.AI("done"),
		),
	)
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("write two files")}, "t")
	ie := interruptFromError(t, err)
	req, ok := ie.Value.(ApprovalRequest)
	if !ok {
		t.Fatalf("interrupt value = %T", ie.Value)
	}
	if len(req.Asks) != 2 {
		t.Fatalf("asks = %+v, want both calls in one envelope", req.Asks)
	}
	// Approve x, deny y — in ONE answer.
	out, err := a.Resume(t.Context(), "t", ApprovalAnswer{Decisions: map[string]AskDecision{
		"1": {Outcome: OutcomeAllow},
		"2": {Outcome: OutcomeDeny},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := out[len(out)-1].Content; got != "done" {
		t.Fatalf("final = %q, want done", got)
	}
	for _, m := range out {
		if m.Role != messages.RoleTool {
			continue
		}
		switch m.ToolCallID {
		case "1":
			if strings.Contains(m.Content, "permission denied") {
				t.Fatalf("x.txt approved by user but denied: %q", m.Content)
			}
		case "2":
			if !strings.Contains(m.Content, "permission denied") {
				t.Fatalf("y.txt denied by user but ran: %q", m.Content)
			}
		}
	}
}
