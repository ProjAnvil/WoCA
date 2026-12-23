package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
)

// awaitCanceled polls until the context's cancel takes effect (AfterFunc
// fires on its own goroutine, so a bare select/default would race).
func awaitCanceled(t *testing.T, canceled <-chan struct{}) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-canceled:
			return
		case <-deadline:
			t.Fatal("run context was not canceled")
		case <-time.After(time.Millisecond):
		}
	}
}

// Given a running model wired to a real cancelable context, When esc is
// pressed once, twice inside the window, and twice with a stale first
// press, Then the single esc only arms, the in-window double esc cancels
// the run, and the slow second press does not.
func TestDoubleEscInterruptsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := make(chan struct{})
	context.AfterFunc(ctx, func() { close(canceled) })

	m := New(nil, nil, config.Config{})
	m.running = true
	m.cancelRun = cancel

	// The first esc only arms (no cancel yet).
	m = press(m, key("esc"))
	select {
	case <-canceled:
		t.Fatal("a single esc must not cancel the run")
	default:
	}
	if m.interrupting {
		t.Fatal("a single esc must not mark an interrupt")
	}
	// The second esc inside the window cancels.
	m = press(m, key("esc"))
	if !m.interrupting {
		t.Fatal("double-esc must mark the interrupt")
	}
	awaitCanceled(t, canceled)
	// A stale lastEsc (outside the window) only re-arms.
	m2 := New(nil, nil, config.Config{})
	m2.running = true
	m2.cancelRun = cancel
	m2.lastEsc = m2.lastEsc.Add(-escDoubleWindow - time.Second)
	m2 = press(m2, key("esc"))
	if m2.interrupting {
		t.Fatal("a slow second esc must not interrupt")
	}
}

// Given a runDone carrying context.Canceled, with and without the
// interrupting flag, When the transcript flushes, Then it renders the
// interrupt marker and never an error banner.
func TestInterruptedRunRendersMarkerNotError(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.running = true
	m.ch = make(chan tea.Msg, 1)
	m.interrupting = true
	mm, _ := m.Update(runDone{err: context.Canceled})
	m = mm.(*Model)
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "interrupted by user") {
		t.Fatalf("transcript missing the interrupt marker:\n%s", joined)
	}
	if strings.Contains(joined, "Error:") {
		t.Fatalf("a user interrupt must not render as an error:\n%s", joined)
	}

	// A context.Canceled without the interrupting flag (canceled elsewhere)
	// still renders as the marker, not a failure.
	m2 := New(nil, nil, config.Config{})
	m2.running = true
	m2.ch = make(chan tea.Msg, 1)
	mm2, _ := m2.Update(runDone{err: fmt.Errorf("wrapped: %w", context.Canceled)})
	m2 = mm2.(*Model)
	m2.flush()
	if !strings.Contains(strings.Join(m2.lines, "\n"), "interrupted by user") {
		t.Fatalf("canceled-without-flag must still render the marker:\n%s", strings.Join(m2.lines, "\n"))
	}
}

// Given a running session, When enter is pressed with a typed line and
// then the run completes naturally, Then the composer clears, the steer
// reaches the agent's queue synchronously (Codex parity), the completion
// leaves the session idle, and the pending steers clear without a second
// run.
func TestEnterWhileRunningSteersImmediately(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m.running = true
	m.ch = make(chan tea.Msg, 1)
	m.input = "focus on the failing test"
	m = press(m, key("enter"))
	if m.input != "" {
		t.Fatalf("steering must clear the composer, got %q", m.input)
	}
	if len(m.pendingSteers) != 1 || m.pendingSteers[0] != "focus on the failing test" {
		t.Fatalf("pendingSteers = %v", m.pendingSteers)
	}
	if got := m.agent.QueuedInputCount(); got != 1 {
		t.Fatalf("agent queued input count = %d, want 1 (steered immediately)", got)
	}

	// The run's tool rounds delivered the steer in-turn (emptying the agent
	// queue), so a natural completion leaves the session idle — the wake
	// driver (wake.go) has nothing queued to wake on.
	m.agent.DrainQueuedInputs()
	mm, _ := m.Update(runDone{result: []messages.Message{messages.AI("done")}})
	m = mm.(*Model)
	if m.running {
		t.Fatal("a natural completion with a delivered steer must leave the session idle")
	}
	if len(m.pendingSteers) != 0 {
		t.Fatalf("pendingSteers must clear on completion, got %v", m.pendingSteers)
	}
}

// Given two lines typed while running, When each enter queues, Then both
// accumulate in order (no last-write-wins) and the footer chip shows the
// count and the latest.
func TestPendingSteersAccumulateInOrder(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.running = true
	m.input = "first"
	m = press(m, key("enter"))
	m.input = "second"
	m = press(m, key("enter"))
	if want := []string{"first", "second"}; len(m.pendingSteers) != 2 || m.pendingSteers[0] != want[0] || m.pendingSteers[1] != want[1] {
		t.Fatalf("pendingSteers = %v, want %v", m.pendingSteers, want)
	}
	if v := m.View(); !strings.Contains(v, "steering (2): second") {
		t.Fatalf("view missing the steering chip:\n%s", v)
	}
}

// Given a running session with a pending steer, When a double-esc
// interrupt lands and its runDone arrives, Then the resubmit flag arms,
// the merged steer dispatches as a brand-new turn (not stranded), and the
// transcript keeps the interrupt marker.
func TestInterruptResubmitsPendingSteersAsFreshTurn(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m.running = true
	m.ch = make(chan tea.Msg, 1)
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.cancelRun = cancel

	m.input = "actually check the tests first"
	m = press(m, key("enter"))
	if len(m.pendingSteers) != 1 {
		t.Fatalf("pendingSteers = %v, want 1 entry", m.pendingSteers)
	}

	m = press(m, key("esc"))
	m = press(m, key("esc"))
	if !m.resubmitSteersAfterInterrupt {
		t.Fatal("interrupting with a pending steer must arm the resubmit")
	}

	mm, _ := m.Update(runDone{err: context.Canceled})
	m = mm.(*Model)
	if m.resubmitSteersAfterInterrupt || len(m.pendingSteers) != 0 {
		t.Fatalf("resubmit flag/pendingSteers must clear, got flag=%v pending=%v", m.resubmitSteersAfterInterrupt, m.pendingSteers)
	}
	if !m.running {
		t.Fatal("the interrupted run must immediately restart with the pending steer")
	}
	if len(m.history) == 0 || m.history[len(m.history)-1].Content != "actually check the tests first" {
		t.Fatalf("history missing the resubmitted steer: %+v", m.history)
	}
	m = drainUntilDone(t, m, m.ch)
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "interrupted") {
		t.Fatalf("transcript missing the interrupt marker:\n%s", strings.Join(m.lines, "\n"))
	}
}

// Given a typed draft held when a permission interrupt arrives, When the
// decision box renders and y answers, Then the view shows the held draft,
// decision keys leave it untouched, and the draft restores afterwards.
func TestDecisionBoxPreservesDraft(t *testing.T) {
	m, answerCh := newPendingModel(t, agent.PermissionRequest{ToolName: "Bash", Reason: "x"})
	// The interrupt arrived on a model that already had a draft typed.
	m.draftHeld = true
	m.draft = "half-typed prompt"
	if v := m.View(); !strings.Contains(v, "half-typed prompt") {
		t.Fatalf("view must show the held draft:\n%s", v)
	}
	if m.input != "" {
		t.Fatalf("decision keys must not touch the draft, got input=%q", m.input)
	}
	m = press(m, key("y"))
	if ans := <-answerCh; ans != "y" {
		t.Fatalf("answer = %v", ans)
	}
	if m.input != "half-typed prompt" || m.cursor != len("half-typed prompt") {
		t.Fatalf("draft not restored: input=%q cursor=%d", m.input, m.cursor)
	}
}

// Given a two-question batch (single-select then multi-select), When the
// options are picked with arrows, enter, and space toggles, Then the
// answers arrive in order, the batch advances between questions, and the
// transcript echoes the combined answer.
func TestAskUserQuestionWithOptions(t *testing.T) {
	q := agent.AskUserRequest{Questions: []tools.Question{
		{
			Question: "deploy where?",
			Options:  []tools.QuestionOption{{Label: "staging"}, {Label: "prod", Description: "careful"}},
		},
		{
			Question:    "which checks?",
			MultiSelect: true,
			Options:     []tools.QuestionOption{{Label: "lint"}, {Label: "test"}, {Label: "e2e"}},
		},
	}}
	m, answerCh := newPendingModel(t, q)

	// The first question renders its options; down + enter picks prod.
	if v := m.View(); !strings.Contains(v, "deploy where?") || !strings.Contains(v, "prod") {
		t.Fatalf("first question view:\n%s", v)
	}
	m = press(m, ctrlKey("down"))
	m = press(m, key("enter"))
	if m.pending == nil || m.askIdx != 1 {
		t.Fatalf("after the first answer: pending=%v idx=%d", m.pending != nil, m.askIdx)
	}

	// The second question is multi-select: space toggles lint and e2e.
	press(m, key(" ")) // toggle lint (highlighted)
	press(m, ctrlKey("down"))
	press(m, ctrlKey("down"))
	press(m, key(" ")) // toggle e2e
	m = press(m, key("enter"))
	ans := <-answerCh
	aa, ok := ans.(agent.AskUserAnswer)
	if !ok || len(aa.Answers) != 2 || aa.Answers[0] != "prod" || aa.Answers[1] != "lint, e2e" {
		t.Fatalf("answers = %+v, want [prod, 'lint, e2e']", ans)
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "answered by user: prod · lint, e2e") {
		t.Fatalf("transcript missing the answer echo:\n%s", strings.Join(m.lines, "\n"))
	}
}

// Given a two-question batch with the first answered, When esc aborts,
// Then the answered-so-far survive and the remaining question gets an
// empty answer.
func TestAskUserQuestionEscSkips(t *testing.T) {
	q := agent.AskUserRequest{Questions: []tools.Question{
		{Question: "a?", Options: []tools.QuestionOption{{Label: "one"}, {Label: "two"}}},
		{Question: "b?", Options: []tools.QuestionOption{{Label: "x"}, {Label: "y"}}},
	}}
	m, answerCh := newPendingModel(t, q)
	press(m, key("enter")) // answer "one" to the first
	press(m, key("esc"))   // skip the rest
	ans := <-answerCh
	aa, ok := ans.(agent.AskUserAnswer)
	if !ok || len(aa.Answers) != 2 || aa.Answers[0] != "one" || aa.Answers[1] != "" {
		t.Fatalf("answers = %+v, want [one, '']", ans)
	}
}

// Given a multi-select question with nothing toggled, When enter
// submits, Then the highlighted option is the single answer.
func TestAskUserQuestionMultiSelectEnterWithoutToggles(t *testing.T) {
	q := agent.AskUserRequest{Questions: []tools.Question{
		{Question: "pick", MultiSelect: true, Options: []tools.QuestionOption{{Label: "a"}, {Label: "b"}}},
	}}
	m, answerCh := newPendingModel(t, q)
	press(m, key("enter"))
	ans := <-answerCh
	aa, ok := ans.(agent.AskUserAnswer)
	if !ok || len(aa.Answers) != 1 || aa.Answers[0] != "a" {
		t.Fatalf("answers = %+v, want [a]", ans)
	}
}

// Given the console attached (production wiring), When a plain prompt is
// submitted, Then it starts a model turn instead of tripping the
// console's unknown-command error, and the transcript echoes it.
func TestDispatchRoutesPlainPromptWithConsole(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m.input = "hello world"
	m = press(m, key("enter"))
	if !m.running {
		m.flush()
		t.Fatalf("plain prompt must start a run, transcript=%v", m.lines)
	}
	m = drainUntilDone(t, m, m.ch)
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if strings.Contains(joined, "unknown command") {
		t.Fatalf("plain prompt misrouted to the console:\n%s", joined)
	}
	if !strings.Contains(joined, "❯ hello world") {
		t.Fatalf("transcript missing the prompt echo:\n%s", joined)
	}
}

// Given a `!command` line, When enter dispatches it, Then no agent run
// starts, the shell output lands in the transcript, and the conversation
// carries the shared [shell] feed.
func TestDispatchRoutesShellLine(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m.input = "!echo shell-works"
	m = press(m, key("enter"))
	if m.running {
		t.Fatal("a shell line must not start an agent run")
	}
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "shell-works") {
		t.Fatalf("transcript missing the shell output:\n%s", joined)
	}
	if len(m.history) != 1 || !strings.Contains(m.history[0].Content, "[shell]") || !strings.Contains(m.history[0].Content, "echo shell-works") {
		t.Fatalf("history missing the [shell] feed: %+v", m.history)
	}
}

// Given an unknown /name and a /name matching a loaded skill, When enter
// dispatches each, Then the unknown line echoes the console error without
// a run and the skill line becomes a model turn carrying the prompt (web
// parity).
func TestDispatchRoutesUnknownAndSkillSlashLines(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m.input = "/nosuch"
	m = press(m, key("enter"))
	if m.running {
		t.Fatal("an unknown command must not start a run")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "unknown command /nosuch") {
		t.Fatalf("transcript missing the unknown-command error:\n%s", strings.Join(m.lines, "\n"))
	}

	// A skill line goes to the model.
	sk := newConsoleModel(t, messages.AI("ok"))
	sk.agent.SetSkills([]skills.Skill{{Name: "pdf", Description: "pdf tools"}})
	sk.input = "/pdf extract the invoice"
	sk = press(sk, key("enter"))
	if !sk.running {
		sk.flush()
		t.Fatalf("a skill line must start a run, transcript=%v", sk.lines)
	}
	if last := sk.history[len(sk.history)-1]; !strings.Contains(last.Content, "/pdf extract the invoice") {
		t.Fatalf("history missing the skill prompt: %+v", last)
	}
}
