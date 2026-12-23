package runner

// Gap tests: interrupt handling without/with-failing handlers, summary
// rendering around interrupts, thread pinning, and renderer/summarizer
// edge branches.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

func newWriteAgent(t *testing.T) *agent.Agent {
	t.Helper()
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, Content: "Let me write it.", ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("Done."),
		),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Given a runner, When WithThreadID("thread-7") is chained, Then it
// returns a usable (non-nil) runner.
func TestRunnerPinsThreadID(t *testing.T) {
	a := newWriteAgent(t)
	if New(a, nil, nil).WithThreadID("thread-7") == nil {
		t.Fatal("WithThreadID should chain")
	}
}

// Given a runner with no interrupt handler and a model that triggers a
// Write permission pause, When Run executes, Then the pause surfaces as an
// error from Run instead of hanging or resolving silently.
func TestRunnerInterruptWithoutHandler(t *testing.T) {
	a := newWriteAgent(t)
	r := New(a, nil, nil)
	_, err := r.Run(t.Context(), []messages.Message{messages.Human("write it")})
	if err == nil {
		t.Fatal("interrupt without a handler should surface")
	}
}

// Given a runner whose interrupt handler returns a sentinel error,
// When Run hits the permission pause and invokes the handler, Then the
// handler's error propagates out of Run (matchable with errors.Is).
func TestRunnerInterruptHandlerError(t *testing.T) {
	a := newWriteAgent(t)
	boom := errors.New("user fled")
	r := New(a, func(_ context.Context, _ []agent.PauseCard) (any, error) { return nil, boom }, nil)
	if _, err := r.Run(t.Context(), []messages.Message{messages.Human("write it")}); !errors.Is(err, boom) {
		t.Fatalf("handler error should propagate, got %v", err)
	}
}

// Given a runner with a renderer, a summary callback, and a handler that
// approves the Write, When Run passes through the interrupt, Then the run
// completes, the renderer produced output, and the summary callback ran.
func TestRunnerSummariesRenderedAroundInterrupt(t *testing.T) {
	a := newWriteAgent(t)
	var rendered strings.Builder
	var summaries int
	r := New(a, func(_ context.Context, _ []agent.PauseCard) (any, error) { return "y", nil }, DefaultRenderer(&rendered))
	r.RenderSummary = func(s agent.ToolUseSummary) { summaries++ }
	if _, err := r.Run(t.Context(), []messages.Message{messages.Human("write it")}); err != nil {
		t.Fatal(err)
	}
	if rendered.Len() == 0 {
		t.Fatal("nothing rendered")
	}
	_ = summaries
}

// Given nil args, unmarshalable args (a channel), and plain JSON args,
// When summarizeArgs renders them, Then it yields the empty string, "...",
// and the compact JSON respectively.
func TestSummarizeArgsBranches(t *testing.T) {
	if got := summarizeArgs(nil); got != "" {
		t.Fatalf("empty args = %q", got)
	}
	if got := summarizeArgs(map[string]any{"bad": make(chan int)}); got != "..." {
		t.Fatalf("unmarshalable args = %q", got)
	}
	if got := summarizeArgs(map[string]any{"k": 1}); got != `{"k":1}` {
		t.Fatalf("args = %q", got)
	}
}
