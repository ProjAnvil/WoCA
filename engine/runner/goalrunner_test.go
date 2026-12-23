package runner

import (
	"bytes"
	"context"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// Given a goal agent whose scripted model plans, hits a Write permission
// pause, resumes after approval, and evaluates complete, When RunGoal runs
// with a handler answering "y", Then the run finishes through the
// interrupt and the renderer produced output.
func TestRunGoalInterruptResume(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.AI("criteria\nthis cycle: write the file"), // assess
			messages.Message{Role: messages.RoleAI, Content: "writing", ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{"file_path": "g.txt", "content": "x"}},
			}}, // execute → permission interrupt
			messages.AI("written and verified"),                                              // execute final after approval
			messages.AI(`{"verdict":"complete","confidence":0.9,"evidence":"file written"}`), // evaluate
		),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault, // permission interrupt path
		RecursionLimit: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetGoal("write a file", "", 5, 1_000_000); err != nil {
		t.Fatal(err)
	}

	rendered := bytes.Buffer{}
	summary := bytes.Buffer{}
	r := New(a, func(_ context.Context, _ []agent.PauseCard) (any, error) { return "y", nil }, DefaultRenderer(&rendered))
	r.RenderSummary = DefaultSummaryRenderer(&summary)

	if _, err := r.RunGoal(t.Context(), []messages.Message{messages.Human("go")}); err != nil {
		t.Fatal(err)
	}
	if rendered.Len() == 0 {
		t.Fatal("renderer produced nothing")
	}
	_ = summary.String()
}

// Given goals carrying evidence, a blocked reason, notes, progress
// entries, and nothing at all, When goalSummary picks the summary line,
// Then the trimmed evidence wins, then the blocked reason, then the last
// note, then the last progress note, and an empty goal yields "".
func TestGoalSummaryPreference(t *testing.T) {
	if got := goalSummary(&agent.Goal{Evidence: " done "}); got != "done" {
		t.Errorf("evidence = %q", got)
	}
	if got := goalSummary(&agent.Goal{BlockedReason: " stuck "}); got != "stuck" {
		t.Errorf("blocked = %q", got)
	}
	if got := goalSummary(&agent.Goal{Notes: []string{"n1", "n2"}}); got != "n2" {
		t.Errorf("notes = %q", got)
	}
	if got := goalSummary(&agent.Goal{Progress: []agent.GoalProgressEntry{{Note: "p1"}, {Note: "p2"}}}); got != "p2" {
		t.Errorf("progress = %q", got)
	}
	if got := goalSummary(&agent.Goal{}); got != "" {
		t.Errorf("empty = %q", got)
	}
}
