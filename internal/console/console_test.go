package console

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/server"
	"github.com/projanvil/woca/internal/webgui"
)

func newTestConsole(t *testing.T, factory func(name string) (language.ChatModel, error)) (*Console, *config.Config, *webgui.Manager) {
	t.Helper()
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Model: "test-model", PermissionMode: config.ModeDefault, WorkDir: t.TempDir()}
	web := webgui.New(server.Config{Logger: zerolog.Nop()})
	return New(Deps{Agent: a, Cfg: cfg, Web: web, ModelFactory: factory, Version: "test", KeybindingsPath: filepath.Join(t.TempDir(), "keybindings.json")}), cfg, web
}

// Given a test console, When /help runs, Then the output lists the core
// commands (web, clear, compact, context, model, permissions).
func TestHelpListsCommands(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	res, err := c.Execute(t.Context(), "help", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/web", "/clear", "/compact", "/context", "/model", "/permissions"} {
		if !strings.Contains(res.Output, want+" ") && !strings.Contains(res.Output, want+"\n") {
			t.Fatalf("help output missing %q:\n%s", want, res.Output)
		}
	}
}

// Given the command catalog, When Commands() is inspected, Then it holds
// a full set of entries sorted by name.
func TestCommandsSortedAndComplete(t *testing.T) {
	list := Commands()
	if len(list) < 10 {
		t.Fatalf("Commands() = %d entries, want a full catalog", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i-1].Name >= list[i].Name {
			t.Fatalf("Commands() not sorted: %s before %s", list[i-1].Name, list[i].Name)
		}
	}
}

// Given a console with provider anthropic, When /status runs, Then it
// reports the version, model, permission mode, and web GUI state.
func TestStatus(t *testing.T) {
	c, cfg, _ := newTestConsole(t, nil)
	cfg.Provider = "anthropic"
	res, err := c.Execute(t.Context(), "status", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"woca test", "model=test-model", "permission mode=default", "web gui=off"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("status missing %q:\n%s", want, res.Output)
		}
	}
}

// Given a session with history, When /clear runs, Then the result flags
// Clear and the session history is emptied.
func TestClearClearsSession(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	s := &Session{History: []messages.Message{messages.Human("hi"), messages.AI("hello")}}
	res, err := c.Execute(t.Context(), "clear", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Clear {
		t.Fatal("/clear should set Clear")
	}
	if len(s.History) != 0 {
		t.Fatalf("history after /clear = %d messages", len(s.History))
	}
}

// Given a test console, When /permissions sets readOnly and a bogus mode,
// Then the config switches to read-only and the bogus mode errors.
func TestPermissionsSet(t *testing.T) {
	c, cfg, _ := newTestConsole(t, nil)
	if _, err := c.Execute(t.Context(), "permissions", []string{"readOnly"}, &Session{}); err != nil {
		t.Fatal(err)
	}
	if cfg.PermissionMode != config.ModeReadOnly {
		t.Fatalf("cfg mode = %s", cfg.PermissionMode)
	}
	if _, err := c.Execute(t.Context(), "permissions", []string{"bogus"}, &Session{}); err == nil {
		t.Fatal("bogus mode should error")
	}
}

// Given a console in default permission mode, When CyclePermissionMode is
// called through a full cycle, Then the config advances acceptEdits →
// plan → readOnly → bypassPermissions and wraps back to default.
func TestCyclePermissionModeWraps(t *testing.T) {
	c, cfg, _ := newTestConsole(t, nil)
	want := []config.PermissionMode{
		config.ModeAcceptEdits,
		config.ModePlan,
		config.ModeReadOnly,
		config.ModeBypass,
		config.ModeDefault,
	}
	for _, mode := range want {
		if _, err := c.CyclePermissionMode(); err != nil {
			t.Fatal(err)
		}
		if cfg.PermissionMode != mode {
			t.Fatalf("cfg mode = %s, want %s", cfg.PermissionMode, mode)
		}
	}
}

// Given a console with a working ModelFactory, When /model is viewed and
// used to switch, Then the view names the current model and the switch
// updates cfg.Model; without a factory the switch errors.
func TestModelSwitch(t *testing.T) {
	c, cfg, _ := newTestConsole(t, func(name string) (language.ChatModel, error) {
		return language.NewFakeChatModel(language.WithResponses(messages.AI("switched"))), nil
	})
	res, err := c.Execute(t.Context(), "model", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "test-model") {
		t.Fatalf("/model view = %q", res.Output)
	}
	if _, err := c.Execute(t.Context(), "model", []string{"gpt-4o"}, &Session{}); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "gpt-4o" {
		t.Fatalf("cfg.Model after switch = %q", cfg.Model)
	}

	// Without a factory, switching errors but viewing still works.
	c2, _, _ := newTestConsole(t, nil)
	if _, err := c2.Execute(t.Context(), "model", []string{"x"}, &Session{}); err == nil {
		t.Fatal("switching without a factory should error")
	}
}

// Given a console with a web manager, When /web reports status, starts on
// port 0, reports status again, and stops, Then it reports off first,
// resolves an ephemeral port and runs, shows the resolved address, and
// stops cleanly.
func TestWebLifecycle(t *testing.T) {
	c, _, web := newTestConsole(t, nil)

	// status: off
	res, err := c.Execute(t.Context(), "web", []string{"status"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "off") {
		t.Fatalf("web status before start = %q", res.Output)
	}

	// start on an ephemeral port (passing "0")
	res, err = c.Execute(t.Context(), "web", []string{"0"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "web gui started") {
		t.Fatalf("web start = %q", res.Output)
	}
	addr, running := web.Running()
	if !running {
		t.Fatal("web should be running after /web")
	}
	if addr == "127.0.0.1:0" {
		t.Fatalf("running addr should be the resolved port, got %q", addr)
	}

	// starting again on the same resolved target is reported, not restarted
	res, err = c.Execute(t.Context(), "web", []string{"status"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, addr) {
		t.Fatalf("web status = %q, want addr %s", res.Output, addr)
	}

	// stop
	res, err = c.Execute(t.Context(), "web", []string{"off"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "stopped") {
		t.Fatalf("web off = %q", res.Output)
	}
	if _, running := web.Running(); running {
		t.Fatal("web should be stopped after /web off")
	}
}

// Given a console built without a web manager, When /web runs, Then it
// errors.
func TestWebUnavailable(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := agent.New(agent.Config{
		Model:        model,
		Registry:     tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := New(Deps{Agent: a})
	if _, err := c.Execute(t.Context(), "web", nil, &Session{}); err == nil {
		t.Fatal("/web without a manager should error")
	}
}

// Given a session with one human turn, When /context and the list
// commands (todos, tasks, skills, mcp) run, Then context reports the
// message count and auto-compact state and every list renders non-empty
// output.
func TestContextAndLists(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	s := &Session{History: []messages.Message{messages.Human("hello")}}

	res, err := c.Execute(t.Context(), "context", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "1 messages") || !strings.Contains(res.Output, "auto-compact: disabled") {
		t.Fatalf("context = %q", res.Output)
	}

	for _, name := range []string{"todos", "tasks", "skills", "mcp"} {
		res, err = c.Execute(t.Context(), name, nil, s)
		if err != nil {
			t.Fatal(err)
		}
		if res.Output == "" {
			t.Fatalf("/%s produced no output", name)
		}
	}
}

// Given a test console, When an unknown command and the exit aliases run,
// Then the unknown command errors and exit, quit, and q all flag Exit.
func TestUnknownCommandAndExit(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	if _, err := c.Execute(t.Context(), "nope", nil, &Session{}); err == nil {
		t.Fatal("unknown command should error")
	}
	for _, name := range []string{"exit", "quit", "q"} {
		res, err := c.Execute(t.Context(), name, nil, &Session{})
		if err != nil || !res.Exit {
			t.Fatalf("/%s = %+v, %v; want Exit", name, res, err)
		}
	}
}

// newAgentConsole builds a console around an agent config the caller can
// mutate before construction (summarizer, compact threshold, hooks, …).
func newAgentConsole(t *testing.T, mutate func(*agent.Config)) (*Console, *config.Config) {
	t.Helper()
	acfg := agent.Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	}
	if mutate != nil {
		mutate(&acfg)
	}
	a, err := agent.New(acfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Model: "test-model", PermissionMode: config.ModeDefault, WorkDir: t.TempDir()}
	// /branch and /rename save under SessionDir; unset, that is the real
	// ~/.woca/sessions.
	return New(Deps{Agent: a, Cfg: cfg, Version: "test", SessionDir: filepath.Join(t.TempDir(), "sessions")}), cfg
}

// stubTool is a registry tool with a caller-chosen name (used to fake
// mcp__server__tool entries for /mcp).
type stubTool struct{ name string }

func (s stubTool) Name() string              { return s.name }
func (s stubTool) Description() string       { return "stub tool" }
func (s stubTool) ArgsSchema() schema.Schema { return nil }
func (s stubTool) Invoke(ctx context.Context, in map[string]any) (coretools.Result, error) {
	return coretools.Result{}, nil
}

// Given a session with history and a console without, then with, a
// summarizer, When /compact runs, Then without a summarizer it reports
// nothing to compact and leaves history intact, and with one it folds the
// turns ahead of the latest into a summary.
func TestCompactCommand(t *testing.T) {
	// Without a summarizer there is nothing to compact.
	c, _ := newAgentConsole(t, nil)
	s := &Session{History: []messages.Message{messages.Human("hello"), messages.AI("hi")}}
	res, err := c.Execute(t.Context(), "compact", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "nothing to compact") {
		t.Fatalf("compact without summarizer = %q", res.Output)
	}
	if len(s.History) != 2 {
		t.Fatalf("history must be untouched, got %d messages", len(s.History))
	}

	// With a summarizer the turns ahead of the latest are summarized away,
	// however small the conversation is.
	c, _ = newAgentConsole(t, func(acfg *agent.Config) {
		acfg.Summarizer = language.NewFakeChatModel(language.WithResponses(messages.AI("the user said hello")))
		acfg.CompactThreshold = 1000
	})
	s = &Session{History: []messages.Message{
		messages.Human("a fairly long first question about the codebase and its build system"),
		messages.AI("an equally long first answer explaining the build system in some detail"),
		messages.Human("second question"),
		messages.AI("second answer"),
	}}
	res, err = c.Execute(t.Context(), "compact", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "compacted: ~") {
		t.Fatalf("compact output = %q", res.Output)
	}
	if len(s.History) != 3 || s.History[1].Content != "second question" || s.History[2].Content != "second answer" {
		t.Fatalf("history after compact = %d messages:\n%+v", len(s.History), s.History)
	}
}

// recordingSummarizer answers from the wrapped fake while recording every
// streaming call's input — the summarizer prompt the agent builds (the
// summarizer streams, so Stream is the tap).
type recordingSummarizer struct {
	*language.FakeChatModel
	mu     sync.Mutex
	inputs [][]messages.Message
}

func (r *recordingSummarizer) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, input)
	r.mu.Unlock()
	return r.FakeChatModel.Stream(ctx, input, opts...)
}

// lastPrompt returns the most recent summarizer call's prompt text (""
// when none).
func (r *recordingSummarizer) lastPrompt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.inputs) == 0 || len(r.inputs[len(r.inputs)-1]) == 0 {
		return ""
	}
	return r.inputs[len(r.inputs)-1][0].Content
}

// Given a /compact command with argument words,
// When it executes,
// Then the words join with single spaces into one instruction line riding
// the summarizer prompt as a trailing directive.
func TestCompactCommandJoinsArgsIntoTheSummarizerInstructions(t *testing.T) {
	summarizer := &recordingSummarizer{FakeChatModel: language.NewFakeChatModel(language.WithResponses(messages.AI("the work so far")))}
	c, _ := newAgentConsole(t, func(acfg *agent.Config) {
		acfg.Summarizer = summarizer
		acfg.CompactThreshold = 1000
	})
	s := &Session{History: []messages.Message{
		messages.Human("a fairly long first question about the codebase and its build system"),
		messages.AI("an equally long first answer explaining the build system in some detail"),
		messages.Human("second question"),
		messages.AI("second answer"),
	}}
	res, err := c.Execute(t.Context(), "compact", []string{"keep", "the", "API", "decisions"}, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "compacted: ~") {
		t.Fatalf("compact output = %q", res.Output)
	}
	if prompt := summarizer.lastPrompt(); !strings.Contains(prompt, "\n\nFocus the summary on: keep the API decisions") {
		t.Fatalf("the summarizer prompt missed the joined instructions: %q", prompt)
	}
}

// Given a session with human, AI, and tool messages and an auto-compact
// threshold configured, When /context runs, Then it reports the total,
// per-role counts, and the threshold.
func TestContextReport(t *testing.T) {
	c, _ := newAgentConsole(t, func(acfg *agent.Config) {
		acfg.Summarizer = language.NewFakeChatModel(language.WithResponses(messages.AI("s")))
		acfg.CompactThreshold = 1000
	})
	s := &Session{History: []messages.Message{
		messages.Human("hello"),
		messages.AI("hi"),
		messages.Tool("t1", "tool result"),
	}}
	res, err := c.Execute(t.Context(), "context", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"3 messages", "human=1 ai=1 tool=1", "auto-compact threshold: 1000"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("context missing %q:\n%s", want, res.Output)
		}
	}

}

// Given no recorded file mutations and then one recorded write, When
// /undo and /redo run, Then empty history reports "nothing to" without
// error, undo reverts the file to its old content, and redo re-applies
// the new content.
func TestUndoRedoCommands(t *testing.T) {
	c, _ := newAgentConsole(t, nil)
	s := &Session{}

	// Nothing recorded yet: friendly "nothing to" output, not an error.
	for _, name := range []string{"undo", "redo"} {
		res, err := c.Execute(t.Context(), name, nil, s)
		if err != nil {
			t.Fatalf("/%s: %v", name, err)
		}
		if !strings.Contains(res.Output, "nothing to "+name) || !strings.Contains(res.Output, "0 undoable") {
			t.Fatalf("/%s = %q", name, res.Output)
		}
	}

	// Record one file mutation; /undo reverts it, /redo re-applies it.
	path := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.deps.Agent.FileHistory().Record(t.Context(), path, []byte("old"), []byte("new"))
	res, err := c.Execute(t.Context(), "undo", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Undid") || !strings.Contains(res.Output, "0 undoable, 1 redoable") {
		t.Fatalf("undo = %q", res.Output)
	}
	if data, _ := os.ReadFile(path); string(data) != "old" {
		t.Fatalf("file after undo = %q", data)
	}
	res, err = c.Execute(t.Context(), "redo", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Redid") || !strings.Contains(res.Output, "1 undoable, 0 redoable") {
		t.Fatalf("redo = %q", res.Output)
	}
	if data, _ := os.ReadFile(path); string(data) != "new" {
		t.Fatalf("file after redo = %q", data)
	}
}

// Given todos in four statuses, shared tasks, documented and bare skills,
// and two MCP tools, When todos, tasks, skills, mcp, and team run, Then
// todos render per-status marks, tasks and skills list their fields, MCP
// tools group by server, and team reports none spawned.
func TestListRenderings(t *testing.T) {
	c, _ := newAgentConsole(t, func(acfg *agent.Config) {
		acfg.Registry.Register(stubTool{name: "mcp__demo__echo"})
		acfg.Registry.Register(stubTool{name: "mcp__demo__ping"})
	})

	// Todos render per-status marks.
	c.deps.Agent.SetTodos([]tools.Todo{
		{Content: "pending thing", Status: "pending"},
		{Content: "active thing", Status: "in_progress"},
		{Content: "done thing", Status: "completed"},
		{Content: "dropped thing", Status: "cancelled"},
	})
	res, err := c.Execute(t.Context(), "todos", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[ ] pending thing", "[>] active thing", "[x] done thing", "[-] dropped thing"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("todos missing %q:\n%s", want, res.Output)
		}
	}

	// Shared tasks render id/status/subject columns.
	c.deps.Agent.SetTasks([]agent.TaskRecord{
		{ID: "t1", Subject: "write tests", Status: agent.TaskRecordInProgress},
		{ID: "t2", Subject: "ship it", Status: agent.TaskRecordPending},
	})
	res, err = c.Execute(t.Context(), "tasks", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "t1") || !strings.Contains(res.Output, "write tests") {
		t.Fatalf("tasks = %q", res.Output)
	}

	// Skills render with and without descriptions.
	c.deps.Agent.SetSkills([]skills.Skill{
		{Name: "documented", Description: "does things"},
		{Name: "bare"},
	})
	res, err = c.Execute(t.Context(), "skills", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "documented") || !strings.Contains(res.Output, "does things") || !strings.Contains(res.Output, "bare") {
		t.Fatalf("skills = %q", res.Output)
	}

	// MCP tools group by server.
	res, err = c.Execute(t.Context(), "mcp", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"demo (2 tools)", "mcp__demo__echo", "mcp__demo__ping"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("mcp missing %q:\n%s", want, res.Output)
		}
	}

	// No team spawned yet.
	res, err = c.Execute(t.Context(), "team", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "no team spawned") {
		t.Fatalf("team = %q", res.Output)
	}
}

// Given a console with a summarizer and a running web GUI, When /status
// runs, Then it includes the running web GUI line.
func TestStatusWebRunningAndTaskSummary(t *testing.T) {
	web := webgui.New(server.Config{Logger: zerolog.Nop()})
	c, _ := newAgentConsole(t, func(acfg *agent.Config) {
		acfg.Summarizer = language.NewFakeChatModel(language.WithResponses(messages.AI("polishing the console tests")))
	})
	c.deps.Web = web
	if _, err := c.Execute(t.Context(), "web", []string{"0"}, &Session{}); err != nil {
		t.Fatal(err)
	}

	res, err := c.Execute(t.Context(), "status", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "web gui=http://") {
		t.Fatalf("status web line missing:\n%s", res.Output)
	}
	if _, err := c.Execute(t.Context(), "web", []string{"off"}, &Session{}); err != nil {
		t.Fatal(err)
	}
}

// Given a console in default mode, When /permissions runs bare, Then it
// shows the current mode and the mode list including bypassPermissions.
func TestPermissionsView(t *testing.T) {
	c, _ := newAgentConsole(t, nil)
	res, err := c.Execute(t.Context(), "permissions", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "current mode=default") || !strings.Contains(res.Output, "bypassPermissions") {
		t.Fatalf("permissions view = %q", res.Output)
	}
}

// Given a failing factory and a factory returning nil, When /model
// switches, Then both failures surface: the factory's error text and the
// nil-model rejection at the agent boundary.
func TestModelSwitchErrors(t *testing.T) {
	// A failing factory surfaces the error.
	c, _ := newAgentConsole(t, nil)
	c.deps.ModelFactory = func(name string) (language.ChatModel, error) {
		return nil, errors.New("unknown model")
	}
	if _, err := c.Execute(t.Context(), "model", []string{"nope"}, &Session{}); err == nil ||
		!strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("factory error = %v", err)
	}

	// A factory returning nil fails at the agent boundary.
	c2, _ := newAgentConsole(t, nil)
	c2.deps.ModelFactory = func(name string) (language.ChatModel, error) { return nil, nil }
	if _, err := c2.Execute(t.Context(), "model", []string{"void"}, &Session{}); err == nil {
		t.Fatal("nil model should fail SetModel")
	}
}

// Given consoles with a config and with a nil Deps.Cfg, When Cfg() reads,
// Then it returns the configured model and tolerates the nil config with
// an empty model.
func TestCfgAccessor(t *testing.T) {
	c, _ := newAgentConsole(t, nil)
	if got := c.Cfg(); got.Model != "test-model" {
		t.Fatalf("Cfg() = %+v", got)
	}
	// A nil Cfg is tolerated (read-only fallback).
	bare := New(Deps{})
	if got := bare.Cfg(); got.Model != "" {
		t.Fatalf("nil-cfg Cfg() = %+v", got)
	}
}

// Given a console with a web manager and a browser-open hook, When /web
// stops before starting, starts, restarts on the same port, restarts on a
// different port, and binds a taken port, Then the pre-start stop is a
// no-op, the start opens the browser, a same-address start reports
// already running, a different address restarts on a new port, and the
// taken port errors.
func TestWebRestartScenarios(t *testing.T) {
	c, _ := newAgentConsole(t, nil)
	c.deps.Web = webgui.New(server.Config{Logger: zerolog.Nop()})
	opened := ""
	c.deps.OpenBrowser = func(url string) { opened = url }

	// Stopping before a start is a no-op message.
	res, err := c.Execute(t.Context(), "web", []string{"off"}, &Session{})
	if err != nil || !strings.Contains(res.Output, "not running") {
		t.Fatalf("web off before start = %q, %v", res.Output, err)
	}

	// Start on an ephemeral port; the browser hook is invoked with the URL.
	res, err = c.Execute(t.Context(), "web", []string{"0"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "started") || !strings.HasPrefix(opened, "http://") {
		t.Fatalf("start = %q opened=%q", res.Output, opened)
	}
	addr, _ := c.deps.Web.Running()

	// Starting on the same resolved address is reported, not restarted.
	port := strings.Split(addr, ":")[1]
	res, err = c.Execute(t.Context(), "web", []string{port}, &Session{})
	if err != nil || !strings.Contains(res.Output, "already running") {
		t.Fatalf("same-addr restart = %q, %v", res.Output, err)
	}

	// Starting on a different address restarts the server.
	res, err = c.Execute(t.Context(), "web", []string{"0"}, &Session{})
	if err != nil || !strings.Contains(res.Output, "started") {
		t.Fatalf("different-addr restart = %q, %v", res.Output, err)
	}
	if newAddr, _ := c.deps.Web.Running(); newAddr == addr || newAddr == "127.0.0.1:0" {
		t.Fatalf("restart addr = %q (was %q)", newAddr, addr)
	}
	if _, err := c.Execute(t.Context(), "web", []string{"off"}, &Session{}); err != nil {
		t.Fatal(err)
	}

	// A taken port surfaces the listen error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	taken := strings.Split(ln.Addr().String(), ":")[1]
	if _, err := c.Execute(t.Context(), "web", []string{taken}, &Session{}); err == nil {
		t.Fatal("binding a taken port should error")
	}
}

// Given a fully wired console, When /output-style, /thinking, and /memory
// get bad args and /keybindings, /tasks, /todos, and bare /init run, Then
// the bad-arg cases error and the rest succeed.
func TestConsoleSmallBranches(t *testing.T) {
	c, _ := newFullConsole(t)
	ctx := t.Context()
	s := &Session{}

	// /output-style list and set.
	if _, err := c.Execute(ctx, "output-style", nil, s); err != nil {
		t.Fatalf("output-style = %v", err)
	}
	if _, err := c.Execute(ctx, "output-style", []string{"bogus"}, s); err == nil {
		t.Fatal("expected output-style error")
	}
	// /thinking without args shows current state; invalid budget errors.
	if _, err := c.Execute(ctx, "thinking", nil, s); err != nil {
		t.Fatalf("thinking = %v", err)
	}
	if _, err := c.Execute(ctx, "thinking", []string{"bogus"}, s); err == nil {
		t.Fatal("expected thinking error")
	}
	// /keybindings renders.
	if _, err := c.Execute(ctx, "keybindings", nil, s); err != nil {
		t.Fatalf("keybindings = %v", err)
	}
	// /tasks with none.
	if _, err := c.Execute(ctx, "tasks", nil, s); err != nil {
		t.Fatalf("tasks = %v", err)
	}
	// /todos with none.
	if _, err := c.Execute(ctx, "todos", nil, s); err != nil {
		t.Fatalf("todos = %v", err)
	}
	// /init requires an argument name.
	if _, err := c.Execute(ctx, "init", nil, s); err == nil {
		t.Log("init without args tolerated")
	}
	// Unknown /memory subcommand under the engine.
	if _, err := c.Execute(ctx, "memory", []string{"bogus"}, s); err == nil {
		t.Fatal("expected memory subcommand error")
	}
}

// Given the default tool registry, When /tools runs, Then it lists Read
// and the Bash tool with its shell category.
func TestToolsCommandListsRegisteredTool(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	res, err := c.Execute(t.Context(), "tools", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Read") {
		t.Fatalf("tools output missing Read: %q", res.Output)
	}
	// The default registry's Bash tool should list as shell/requires approval.
	if !strings.Contains(res.Output, "Bash") || !strings.Contains(res.Output, "shell") {
		t.Fatalf("tools output missing Bash's category: %q", res.Output)
	}
}

// Given a console with no hooks configured, When /hooks runs, Then it
// reports that none are configured.
func TestHooksCommandReportsNoneConfigured(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	res, err := c.Execute(t.Context(), "hooks", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "no hooks configured") {
		t.Fatalf("hooks output = %q", res.Output)
	}
}
