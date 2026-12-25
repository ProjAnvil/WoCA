package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/console"
)

// newFakeAgent builds a bypass-permission agent over a scripted fake model.
func newFakeAgent(t *testing.T, responses ...messages.Message) *agent.Agent {
	t.Helper()
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(responses...),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		RecursionLimit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// newConsoleModel builds a TUI model with the console command layer attached.
func newConsoleModel(t *testing.T, responses ...messages.Message) *Model {
	t.Helper()
	a := newFakeAgent(t, responses...)
	cfg := config.Config{}
	c := console.New(console.Deps{Agent: a, Cfg: &cfg})
	m := New(a, nil, cfg)
	m.SetConsole(c)
	return m
}

// newCompactConsoleModel builds a console-backed TUI model whose agent can
// compact: a pinned fake summarizer over the scripted chat model.
func newCompactConsoleModel(t *testing.T) *Model {
	t.Helper()
	a, err := agent.New(agent.Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Summarizer:     language.NewFakeChatModel(language.WithResponses(messages.AI("the work so far"))),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{}
	m := New(a, nil, cfg)
	m.SetConsole(console.New(console.Deps{Agent: a, Cfg: &cfg}))
	return m
}

// drainUntilDone pumps messages from a run channel into the model until the
// run completes (runDone), failing the test on timeout.
func drainUntilDone(t *testing.T, m *Model, ch <-chan tea.Msg) *Model {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case msg, ok := <-ch:
			if !ok {
				return m
			}
			mm, _ := m.Update(msg)
			m = mm.(*Model)
			if _, done := msg.(runDone); done {
				return m
			}
		case <-deadline:
			t.Fatal("run did not finish in time")
		}
	}
}

// Given a model with no console attached, When /help and a plain prompt
// go through handleCommand, Then /help is handled with the limited
// built-in help and plain prompts are not claimed as commands.
func TestHandleCommandWithoutConsole(t *testing.T) {
	m := New(nil, nil, config.Config{})
	handled, cmd := m.handleCommand("/help")
	if !handled || cmd != nil {
		t.Fatalf("bare /help: handled=%v cmd=%v", handled, cmd)
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "Commands:") {
		t.Fatalf("transcript missing the limited help:\n%s", strings.Join(m.lines, "\n"))
	}
	if handled, _ := m.handleCommand("hello"); handled {
		t.Fatal("plain prompts are not commands")
	}
}

// Given a model with a console attached, When a bare slash, an unknown
// command, /clear, and /help go through handleCommand, Then the slash is
// not handled, the unknown command echoes its error, /clear wipes the
// transcript, draft, and history, and /help prints the full catalog.
func TestHandleCommandWithConsole(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))

	// "/" alone parses to an empty command.
	if handled, _ := m.handleCommand("/"); handled {
		t.Fatal(`handleCommand("/") must not claim handling`)
	}
	// Unknown commands surface their error in the transcript.
	if handled, _ := m.handleCommand("/nosuch"); !handled {
		t.Fatal("unknown command must be handled (error echoed)")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "Error: unknown command /nosuch") {
		t.Fatalf("transcript missing the command error:\n%s", strings.Join(m.lines, "\n"))
	}
	// /clear wipes the transcript, the draft and the history.
	m.write("stuff\n")
	m.history = []messages.Message{messages.Human("old")}
	if handled, _ := m.handleCommand("/clear"); !handled {
		t.Fatal("/clear must be handled")
	}
	if len(m.lines) != 1 || m.lines[0] != "conversation cleared" || m.history != nil {
		t.Fatalf("after /clear: lines=%v history=%d", m.lines, len(m.history))
	}
	if len(m.viewport.Visible()) != 1 {
		t.Fatalf("viewport not reset: %v", m.viewport.Visible())
	}
	// /help prints the full catalog through the console.
	if handled, _ := m.handleCommand("/help"); !handled {
		t.Fatal("/help must be handled")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "/theme") {
		t.Fatalf("transcript missing the console help:\n%s", strings.Join(m.lines, "\n"))
	}
}

// Given a console-backed model, When /init is handled, Then it starts a
// run, the transcript shows the /init output, and the generated prompt is
// auto-submitted as a user turn.
func TestHandleCommandInitSubmitsPrompt(t *testing.T) {
	m := newConsoleModel(t, messages.AI("guide written"))
	handled, cmd := m.handleCommand("/init")
	if !handled || cmd == nil {
		t.Fatalf("/init: handled=%v cmd=%v", handled, cmd)
	}
	if !m.running {
		t.Fatal("the /init prompt must start a run")
	}
	m = drainUntilDone(t, m, m.ch)
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "Analyzing the codebase") {
		t.Fatalf("transcript missing the /init output:\n%s", joined)
	}
	if !strings.Contains(joined, "❯ Please analyze this codebase") {
		t.Fatalf("transcript missing the auto-submitted prompt:\n%s", joined)
	}
}

// Given a /compact command,
// When it runs off the Update loop,
// Then a dim status line holds its place while submission is blocked, and
// compactDoneMsg applies the rewritten history and prints the result line.
func TestCompactCommandRunsAsyncWithAStatusLine(t *testing.T) {
	m := newCompactConsoleModel(t)
	m.history = []messages.Message{
		messages.Human("a fairly long first question about the codebase"),
		messages.AI("an equally long first answer about the codebase"),
		messages.Human("second question"),
		messages.AI("second answer"),
	}

	handled, cmd := m.handleCommand("/compact keep the API work")
	if !handled || cmd == nil {
		t.Fatalf("/compact: handled=%v cmd=%v", handled, cmd)
	}
	if !m.compacting {
		t.Fatal("the compaction must be marked in flight")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "· compacting context…") {
		t.Fatalf("transcript missing the status line:\n%s", strings.Join(m.lines, "\n"))
	}
	// Submission waits the compaction out: the draft stays un-submitted.
	m.input = "a new prompt"
	m.cursor = len(m.input)
	mm, _ := m.Update(key("enter"))
	m = mm.(*Model)
	if m.input != "a new prompt" || !m.compacting {
		t.Fatalf("enter during a compaction must keep the draft: input=%q", m.input)
	}

	msg := cmd()
	mm, _ = m.Update(msg)
	m = mm.(*Model)
	if m.compacting {
		t.Fatal("the compaction must be done")
	}
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "compacted: ~") {
		t.Fatalf("transcript missing the result line:\n%s", joined)
	}
	if len(m.history) != 3 || m.history[1].Content != "second question" {
		t.Fatalf("history after the async compact = %+v", m.history)
	}
}

// Given a prompt referencing a workspace file, When historyForRun runs,
// Then the run history expands the file's contents while the display
// history keeps the original prompt verbatim.
func TestHistoryForRunExpandsFileReferencesWithoutChangingDisplayHistory(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("file context"), 0o644); err != nil {
		t.Fatal(err)
	}
	model := New(nil, nil, config.Config{WorkDir: workspace})
	model.history = []messages.Message{messages.Human("read @note.txt")}

	runHistory, err := model.historyForRun()
	if err != nil {
		t.Fatal(err)
	}
	if got := model.history[len(model.history)-1].Content; got != "read @note.txt" {
		t.Fatalf("display history = %q, want original prompt", got)
	}
	if got := runHistory[len(runHistory)-1].Content; !strings.Contains(got, "file context") {
		t.Fatalf("run history omitted referenced file: %q", got)
	}
}

// Given a history whose last Human is a persisted stop notice
// (`<run-stopped .../>`, a machine tag, not a prompt), When historyForRun
// folds, Then the fold takes the previous real Human as the prompt, the
// tag stays out of the run history, and the display history is unchanged.
func TestHistoryForRunFoldsPromptBeforeStopNotice(t *testing.T) {
	model := New(nil, nil, config.Config{WorkDir: t.TempDir()})
	model.history = []messages.Message{
		messages.Human("first question"),
		messages.AI("first answer"),
		messages.Human("cancelled question"),
		messages.Human(`<run-stopped run="run-1" reason="user_stop"/>`),
	}

	runHistory, err := model.historyForRun()
	if err != nil {
		t.Fatal(err)
	}
	last := runHistory[len(runHistory)-1]
	if last.Role != messages.RoleHuman || last.Content != "cancelled question" {
		t.Fatalf("folded prompt = %+v, want the human before the stop notice", last)
	}
	for _, m := range runHistory {
		if strings.HasPrefix(m.Content, "<run-stopped") {
			t.Fatalf("stop notice leaked into the run history: %+v", runHistory)
		}
	}
	if len(model.history) != 4 {
		t.Fatalf("display history changed: %+v", model.history)
	}
}

// Given a stop notice with no earlier Human, for every stop cause, When
// historyForRun runs, Then there is nothing to fold: the history passes
// through unchanged.
func TestHistoryForRunStopNoticeWithoutEarlierHuman(t *testing.T) {
	for _, cause := range []string{"parked_ttl", "server_stop", "lease_lost"} {
		model := New(nil, nil, config.Config{WorkDir: t.TempDir()})
		model.history = []messages.Message{
			messages.AI("stale reply"),
			messages.Human(`<run-stopped run="run-2" reason="` + cause + `"/>`),
		}

		runHistory, err := model.historyForRun()
		if err != nil {
			t.Fatal(err)
		}
		if len(runHistory) != 2 || runHistory[0].Content != "stale reply" ||
			runHistory[1].Content != `<run-stopped run="run-2" reason="`+cause+`"/>` {
			t.Fatalf("run history = %+v, want the unchanged passthrough for %s", runHistory, cause)
		}
	}
}

// Given a draft referencing a file outside the workspace, When enter is
// pressed, Then the draft is kept, no run starts, and neither the history
// nor the user blocks gain an entry.
func TestInvalidFileReferenceKeepsDraftWithoutAppendingTranscript(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(filepath.Dir(workspace), "outside.txt")
	if err := os.WriteFile(outside, []byte("private"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(outside) })
	model := New(nil, nil, config.Config{WorkDir: workspace})
	model.input = "read @../outside.txt"
	model.cursor = len(model.input)

	model = press(model, key("enter"))
	if model.input != "read @../outside.txt" || model.running {
		t.Fatalf("draft=%q running=%v", model.input, model.running)
	}
	if len(model.history) != 0 {
		t.Fatalf("invalid submission changed history=%d", len(model.history))
	}
	for _, block := range model.blocks {
		if block.kind == blockUser {
			t.Fatalf("invalid submission appended a user block: %#v", model.blocks)
		}
	}
}

// Given todos in all four statuses with one active, When the view
// renders, Then the todo panel shows each with its status mark and the
// active form.
func TestViewTodoPanel(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.todos = []tools.Todo{
		{Content: "alpha", Status: "in_progress", ActiveForm: "doing alpha"},
		{Content: "beta", Status: "completed"},
		{Content: "gamma", Status: "cancelled"},
		{Content: "delta", Status: "pending"},
	}
	v := m.View()
	for _, want := range []string{"Todo list", "[>]", "doing alpha", "[x] beta", "[-] gamma", "[ ] delta"} {
		if !strings.Contains(v, want) {
			t.Fatalf("todo panel missing %q:\n%s", want, v)
		}
	}
}

// Given a running session, a slash prefix, a live console config
// overriding a static model, and an active goal, When the view renders,
// Then it shows the thinking spinner, the command menu rows, the
// live-model footer segment, and the goal segment.
func TestViewFooterAndMenus(t *testing.T) {
	m := New(nil, nil, config.Config{Model: "cfg-model", PermissionMode: config.ModeDefault})
	// A running session with nothing in flight shows the thinking spinner.
	m.running = true
	if v := m.View(); !strings.Contains(v, "thinking") {
		t.Fatalf("running view missing the thinking spinner:\n%s", v)
	}
	// The command menu renders rows for a slash prefix.
	m.running = false
	m.input = "/"
	v := m.View()
	if !strings.Contains(v, "/help") || !strings.Contains(v, "/exit") {
		t.Fatalf("command menu missing entries:\n%s", v)
	}
	if !strings.Contains(v, "model=cfg-model") {
		t.Fatalf("footer missing the static model:\n%s", v)
	}
	// A live console configuration overrides the static one in the footer.
	a := newFakeAgent(t)
	cfg := config.Config{Model: "static"}
	c := console.New(console.Deps{Agent: a, Cfg: &cfg})
	cfg.Model = "live-model"
	m.SetConsole(c)
	if v := m.View(); !strings.Contains(v, "model=live-model") {
		t.Fatalf("footer missing the live model:\n%s", v)
	}
	// An active goal adds its segment to the footer.
	if _, err := a.SetGoal("ship it", "", 3, 1000); err != nil {
		t.Fatal(err)
	}
	m.agent = a
	if v := m.View(); !strings.Contains(v, "goal[active]") || !strings.Contains(v, "cycle 0/3") {
		t.Fatalf("footer missing the goal segment:\n%s", v)
	}
}
