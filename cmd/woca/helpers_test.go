package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/repl"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// isolateEnv points HOME and the woca env overrides at a temp directory so
// tests never touch the developer's real ~/.woca state, and disables browser
// opening. Returns the temp home.
func isolateEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WOCA_DB", filepath.Join(home, "woca.db"))
	t.Setenv("WOCA_PLUGIN_ROOT", filepath.Join(home, "plugins"))
	return home
}

// seedSettings opens the isolated settings DB, applies key=value pairs, and
// saves. Tests use it to pin cheap defaults (e.g. memory-engine=none) before
// buildAgent/run.
func seedSettings(t *testing.T, pairs ...[2]string) {
	t.Helper()
	st, err := settingsstore.Open(os.Getenv("WOCA_DB"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Load()
	for _, p := range pairs {
		if err := settings.Apply(&cfg, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

// fakeOpenAI starts an OpenAI-compatible chat-completions server that always
// replies with content, handling both plain and streaming requests. Returns
// its base URL.
func fakeOpenAI(t *testing.T, content string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeChunk := func(delta map[string]any, finish any) {
			chunk := map[string]any{
				"id":     "chatcmpl-1",
				"object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         delta,
					"finish_reason": finish,
				}},
			}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		writeChunk(map[string]any{"role": "assistant", "content": content}, nil)
		writeChunk(map[string]any{}, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// baseOpts returns agentbuild.Options wired to an isolated environment with
// the OpenAI provider pointed at url and a temp workdir.
func baseOpts(t *testing.T, url string) assembly.Options {
	t.Helper()
	return assembly.Options{Options: agentbuild.Options{
		Provider: "openai",
		Model:    "gpt-test",
		APIKey:   "test-key",
		BaseURL:  url,
		Workdir:  t.TempDir(),
	}}
}

// Given messages interleaving system and conversation turns, When
// stripSystem filters them, Then only the human and AI messages
// remain, in order.
func TestStripSystem(t *testing.T) {
	msgs := []messages.Message{
		messages.System("sys"),
		messages.Human("hi"),
		messages.AI("hello"),
		messages.System("sys2"),
	}
	got := stripSystem(msgs)
	if len(got) != 2 || got[0].Content != "hi" || got[1].Content != "hello" {
		t.Fatalf("stripSystem = %+v", got)
	}
}

// Given WOCA_TURN_TOKEN_BUDGET values that are empty, blank, valid,
// non-numeric, and negative, When turnTokenBudgetFromEnv parses each,
// Then only the valid value yields its number and the rest yield 0.
func TestTurnTokenBudgetFromEnv(t *testing.T) {
	for _, c := range []struct {
		val  string
		want int
	}{
		{"", 0},
		{"  ", 0},
		{"5000", 5000},
		{"abc", 0},
		{"-3", 0},
	} {
		t.Setenv("WOCA_TURN_TOKEN_BUDGET", c.val)
		if got := turnTokenBudgetFromEnv(); got != c.want {
			t.Errorf("turnTokenBudgetFromEnv(%q) = %d, want %d", c.val, got, c.want)
		}
	}
}

// Given stdin inputs "y", an empty line, "Q", and EOF, When readYesNo
// reads each, Then it returns "y", "n", "q", and "n" respectively.
func TestReadYesNo(t *testing.T) {
	if got, _ := readYesNo(bufio.NewReader(strings.NewReader("y\n"))); got != "y" {
		t.Errorf("readYesNo y = %v", got)
	}
	if got, _ := readYesNo(bufio.NewReader(strings.NewReader("\n"))); got != "n" {
		t.Errorf("readYesNo empty = %v", got)
	}
	if got, _ := readYesNo(bufio.NewReader(strings.NewReader("Q\n"))); got != "q" {
		t.Errorf("readYesNo Q = %v", got)
	}
	if got, _ := readYesNo(bufio.NewReader(strings.NewReader(""))); got != "n" {
		t.Errorf("readYesNo EOF = %v", got)
	}
}

// Given the multi flag true and false, When multiHint renders, Then it
// returns the comma-separated hint and an empty string respectively.
func TestMultiHint(t *testing.T) {
	if multiHint(true) != " (comma-separated)" || multiHint(false) != "" {
		t.Fatal("multiHint")
	}
}

// Given a strings.Reader, When isTerminal checks it, Then it reports
// not a terminal.
func TestIsTerminal(t *testing.T) {
	if isTerminal(strings.NewReader("x")) {
		t.Fatal("string reader is not a terminal")
	}
}

// Given an echoing command and a failing (exit 3) command, When
// RunShell executes each, Then the first captures its output and the
// second reports the exit status.
func TestRunShellCommand(t *testing.T) {
	if out := repl.RunShell("echo shell-ok"); !strings.Contains(out, "shell-ok") {
		t.Fatalf("echo out = %q", out)
	}
	out := repl.RunShell("exit 3")
	if !strings.Contains(out, "[exit:") {
		t.Fatalf("failing out = %q", out)
	}
}

// Given an empty session, When saveLastSession runs, Then no file is
// written; given a real agent and messages, When endSession runs, Then
// a non-empty last-session.jsonl is written.
func TestSaveLastSessionAndEndSession(t *testing.T) {
	home := isolateEnv(t)
	saveLastSession(nil, nil) // early return, no file written
	if _, err := os.Stat(filepath.Join(home, ".woca", "last-session.jsonl")); !os.IsNotExist(err) {
		t.Fatal("empty session should not write a file")
	}

	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	endSession(t.Context(), []messages.Message{messages.Human("hi")}, a)
	data, err := os.ReadFile(filepath.Join(home, ".woca", "last-session.jsonl"))
	if err != nil || len(data) == 0 {
		t.Fatalf("last-session file: %v %d bytes", err, len(data))
	}
}

// Given an agent with no hooks, When submitHooks runs, Then the prompt
// passes through unchanged; given a UserPromptSubmit hook that echoes
// feedback, Then the feedback is prepended to the prompt.
func TestSubmitHooks(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	// No hooks: prompt passes through unchanged.
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := submitHooks(t.Context(), a, "hello"); got != "hello" {
		t.Fatalf("no-hook submitHooks = %q", got)
	}

	// A UserPromptSubmit hook that prints feedback prepends it.
	dir := t.TempDir()
	cfg := hooks.Config{UserPromptSubmit: []hooks.Entry{{
		Hooks: []hooks.Hook{{Type: "command", Command: "echo hook-feedback"}},
	}}}
	a2, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(dir),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
		Hooks:          hooks.NewRunner(cfg, dir, "woca"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := submitHooks(t.Context(), a2, "hello")
	if !strings.HasPrefix(got, "hook-feedback") || !strings.HasSuffix(got, "hello") {
		t.Fatalf("hook submitHooks = %q", got)
	}
}

// Given non-interactive and interactive interrupt handlers, When each
// handles permission, ask-user, and plan-approval cards (plus an
// unknown type), Then non-interactive denies permissions and plans and
// answers asks empty, interactive reads y/n and free text from stdin
// (EOF on a plan denies), and the unknown type errors.
func TestInterruptHandler(t *testing.T) {
	var stderr bytes.Buffer
	nonInteractive := interruptHandler(bufio.NewReader(strings.NewReader("")), false, &stderr)

	// Permission, non-interactive: denied.
	v, err := nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.PermissionRequest{ToolName: "Bash", Reason: "runs stuff"}}})
	if err != nil || v != "n" {
		t.Fatalf("non-interactive permission = %v %v", v, err)
	}

	// AskUser, non-interactive: empty answers.
	ans, err := nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.AskUserRequest{Questions: []tools.Question{{Question: "q1"}, {Question: "q2", MultiSelect: true}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if aa, ok := ans.(agent.AskUserAnswer); !ok || len(aa.Answers) != 0 {
		t.Fatalf("non-interactive ask = %#v", ans)
	}

	// Plan approval, non-interactive: denied.
	v, err = nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.PlanApprovalRequest{Plan: "do it"}}})
	if err != nil || v != "n" {
		t.Fatalf("non-interactive plan = %v %v", v, err)
	}

	// Unknown interrupt type.
	if _, err := nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: 42}}); err == nil {
		t.Fatal("unknown interrupt should error")
	}

	interactive := interruptHandler(bufio.NewReader(strings.NewReader("y\n")), true, &stderr)
	v, err = interactive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.PermissionRequest{ToolName: "Bash", Reason: "runs stuff"}}})
	if err != nil || v != "y" {
		t.Fatalf("interactive permission = %v %v", v, err)
	}

	interactive = interruptHandler(bufio.NewReader(strings.NewReader("a\nb\n")), true, &stderr)
	ans, err = interactive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.AskUserRequest{Questions: []tools.Question{{Question: "q1"}, {Question: "q2", MultiSelect: true}}}}})
	if err != nil {
		t.Fatal(err)
	}
	aa := ans.(agent.AskUserAnswer)
	if len(aa.Answers) != 2 || aa.Answers[0] != "a" || aa.Answers[1] != "b" {
		t.Fatalf("interactive ask = %#v", ans)
	}

	interactive = interruptHandler(bufio.NewReader(strings.NewReader("")), true, &stderr)
	v, err = interactive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.PlanApprovalRequest{Plan: "the plan"}}})
	if err != nil || v != "n" {
		t.Fatalf("interactive plan EOF = %v %v", v, err)
	}
}

// Given an ApprovalRequest envelope with a Bash permission, a plan,
// and an ask_user question, When the Task-5 envelope handler iterates
// the asks into one ApprovalAnswer (per-ask y/N; ask_user collects
// text), Then non-interactive runs fail closed (permission and plan
// denied, ask allowed with empty answers) and interactive runs answer
// each ask from stdin.
func TestInterruptHandlerApprovalEnvelope(t *testing.T) {
	var stderr bytes.Buffer
	envelope := agent.ApprovalRequest{Asks: []agent.Ask{
		{CallID: "b1", ToolName: "Bash", Reason: "Run command: make", SessionRuleKey: "bash:make*"},
		{CallID: "e1", ToolName: "ExitPlanMode", Plan: "the plan"},
		{CallID: "q1", ToolName: "AskUserQuestion", Questions: []tools.Question{{Question: "pick"}}},
	}}

	// Non-interactive: every permission/plan ask denied, ask_user empty.
	nonInteractive := interruptHandler(bufio.NewReader(strings.NewReader("")), false, &stderr)
	v, err := nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: envelope}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok := v.(agent.ApprovalAnswer)
	if !ok {
		t.Fatalf("resume value = %T, want ApprovalAnswer", v)
	}
	if d := ans.Decisions["b1"]; d.Outcome != agent.OutcomeDeny {
		t.Fatalf("b1 = %+v, want deny", d)
	}
	if d := ans.Decisions["e1"]; d.Outcome != agent.OutcomeDeny {
		t.Fatalf("e1 = %+v, want deny", d)
	}
	if d := ans.Decisions["q1"]; d.Outcome != agent.OutcomeAllow || len(d.Answers) != 0 {
		t.Fatalf("q1 = %+v, want allow with empty answers", d)
	}

	// Interactive: y for the Bash, n for the plan, free text for the ask.
	interactive := interruptHandler(bufio.NewReader(strings.NewReader("y\nn\npick-one\n")), true, &stderr)
	v, err = interactive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: envelope}})
	if err != nil {
		t.Fatal(err)
	}
	ans, ok = v.(agent.ApprovalAnswer)
	if !ok {
		t.Fatalf("resume value = %T, want ApprovalAnswer", v)
	}
	if d := ans.Decisions["b1"]; d.Outcome != agent.OutcomeAllow || d.Grant != agent.GrantNone {
		t.Fatalf("b1 = %+v, want once-allow", d)
	}
	if d := ans.Decisions["e1"]; d.Outcome != agent.OutcomeDeny {
		t.Fatalf("e1 = %+v, want deny", d)
	}
	if d := ans.Decisions["q1"]; len(d.Answers) != 1 || d.Answers[0] != "pick-one" {
		t.Fatalf("q1 = %+v, want the typed answer", d)
	}
}

// Given a subagent-wrapped permission interrupt, When the handler
// handles it non-interactively and interactively, Then both decide
// like a plain permission (n then y) and the interactive prompt names
// the subagent.
func TestInterruptHandlerSubagent(t *testing.T) {
	sub := agent.SubagentInterrupt{
		Subagent: "reviewer",
		Inner:    agent.PermissionRequest{ToolName: "Write", Reason: "edit file"},
	}

	// Non-interactive: denied, same posture as a plain permission.
	var stderr bytes.Buffer
	nonInteractive := interruptHandler(bufio.NewReader(strings.NewReader("")), false, &stderr)
	v, err := nonInteractive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: sub}})
	if err != nil || v != "n" {
		t.Fatalf("non-interactive subagent = %v %v", v, err)
	}

	// Interactive: "y" approves; the prompt names the subagent.
	interactive := interruptHandler(bufio.NewReader(strings.NewReader("y\n")), true, &stderr)
	v, err = interactive(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: sub}})
	if err != nil || v != "y" {
		t.Fatalf("interactive subagent = %v %v", v, err)
	}
	if !strings.Contains(stderr.String(), "reviewer") {
		t.Fatalf("prompt should name the subagent, got %q", stderr.String())
	}
}

func http_Mux(t *testing.T, routes ...string) string {
	t.Helper()
	mux := http.NewServeMux()
	for i := 0; i+1 < len(routes); i += 2 {
		body := routes[i+1]
		mux.HandleFunc(routes[i], func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(body, "invalid_grant") {
				w.WriteHeader(http.StatusBadRequest)
			}
			w.Write([]byte(body))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRunREPLCommands drives the console command surface through the REPL so
// the closures wired in newConsole (model factory, quota, thinking, theme,
// settings rebuilds, memory workspace) execute.

func fakeOpenAIToolFlow(t *testing.T, final string) string {
	t.Helper()
	var calls atomic.Int32
	srv := newFakeStreamServer(t, func() []map[string]any {
		if calls.Add(1) == 1 {
			return []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"index": 0,
						"id":    "call_1",
						"type":  "function",
						"function": map[string]any{
							"name":      "Write",
							"arguments": `{"file_path":"note.txt","content":"written"}`,
						},
					}},
				},
				"finish_reason": nil,
			}, {
				"index":         0,
				"delta":         map[string]any{},
				"finish_reason": "tool_calls",
			}}
		}
		return []map[string]any{{
			"index":         0,
			"delta":         map[string]any{"role": "assistant", "content": final},
			"finish_reason": nil,
		}, {
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "stop",
		}}
	})
	return srv
}

// newFakeStreamServer starts a chat-completions SSE server driven by a
// per-request choice producer.

func newFakeStreamServer(t *testing.T, choices func() []map[string]any) string {
	t.Helper()
	srv := startHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, ch := range choices() {
			chunk := map[string]any{"id": "c1", "object": "chat.completion.chunk", "choices": []map[string]any{ch}}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	return srv
}

func startHTTPServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := &http.Server{Handler: h}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

// TestRunResumeCheckpointSuccess covers the --resume-checkpoint flow end to
// end: run one produces a persisted interrupt checkpoint (a Write permission
// request denied non-interactively), run two resumes it and approves.

func fakeOpenAICustomToolFlow(t *testing.T, tool string, args string, final string) string {
	t.Helper()
	var calls atomic.Int32
	return newFakeStreamServer(t, func() []map[string]any {
		if calls.Add(1) == 1 {
			return []map[string]any{{
				"index": 0,
				"delta": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"index": 0, "id": "call_1", "type": "function",
						"function": map[string]any{"name": tool, "arguments": args},
					}},
				},
				"finish_reason": nil,
			}, {
				"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
			}}
		}
		return []map[string]any{{
			"index": 0, "delta": map[string]any{"role": "assistant", "content": final}, "finish_reason": nil,
		}, {
			"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
		}}
	})
}

// stubBrowserOpen swaps agentbuild.OpenBrowser for the duration of t so no
// browser is launched. It records every URL and, when fetch is true, issues a
// GET so flows that need the URL visited still work.
func stubBrowserOpen(t *testing.T, fetch bool) *[]string {
	t.Helper()
	var got []string
	old := agentbuild.OpenBrowser
	agentbuild.OpenBrowser = func(url string) {
		got = append(got, url)
		if !fetch {
			return
		}
		resp, err := http.Get(url)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	t.Cleanup(func() { agentbuild.OpenBrowser = old })
	return &got
}

// Given os.Stdin under go test, When isTerminal checks it, Then it
// reports not a terminal.
func TestIsTerminalStdin(t *testing.T) {
	// os.Stdin implements Fd(); under go test it is not a TTY.
	if isTerminal(os.Stdin) {
		t.Fatal("test stdin should not be a terminal")
	}
}

// Given two ask questions but stdin holding only one answer, When the
// interactive handler reads past EOF, Then the second answer is
// appended empty and no error surfaces.
func TestInterruptHandlerAskUserShortInput(t *testing.T) {
	var stderr bytes.Buffer
	// Two questions but input for only one: the second read errors and the
	// answer is appended empty.
	h := interruptHandler(bufio.NewReader(strings.NewReader("one\n")), true, &stderr)
	ans, err := h(context.Background(), []agent.PauseCard{{NS: "ns-a", Value: agent.AskUserRequest{Questions: []tools.Question{{Question: "a"}, {Question: "b"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	aa := ans.(agent.AskUserAnswer)
	if len(aa.Answers) != 2 || aa.Answers[0] != "one" || aa.Answers[1] != "" {
		t.Fatalf("answers = %#v", aa.Answers)
	}
}

// Given HOME unset and a temp working directory, When saveLastSession
// snapshots the session, Then the file lands relative to the working
// directory without crashing.
func TestSaveLastSessionNoHome(t *testing.T) {
	// HOME unset: DefaultDir is "" and the snapshot lands relative to the
	// (temp) working directory without crashing.
	t.Setenv("HOME", "")
	t.Chdir(t.TempDir())
	saveLastSession([]messages.Message{messages.Human("x")}, nil)
}

// Given last-session.jsonl existing as a directory, When endSession
// writes the snapshot, Then the write fails and prints an error
// instead of crashing.
func TestSaveLastSessionWriteError(t *testing.T) {
	home := isolateEnv(t)
	// last-session.jsonl exists as a directory: the snapshot write fails
	// and prints an error instead of crashing.
	dir := filepath.Join(home, ".woca", "last-session.jsonl")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	endSession(t.Context(), []messages.Message{messages.Human("x")}, nil)
}

// Given no --db flag so the WOCA_DB env target is used, When config
// list/set/get run (the secret read back masked) and mcp auth resolves
// via env, Then the config commands succeed and the unreachable OAuth
// endpoint fails as expected.
func TestConfigSecretRoundTripAndEnvDB(t *testing.T) {
	home := isolateEnv(t)

	// Without --db the WOCA_DB env target is used.
	if err := execCmd(t, "config", "list"); err != nil {
		t.Fatal(err)
	}
	if err := execCmd(t, "config", "set", "anthropic-api-key", "sk-x"); err != nil {
		t.Fatal(err)
	}
	// A set secret reads back masked.
	if err := execCmd(t, "config", "get", "anthropic-api-key"); err != nil {
		t.Fatal(err)
	}
	// mcp auth without --db also resolves via env.
	if err := execCmd(t, "mcp", "auth", "srv", "http://127.0.0.1:1/mcp"); err == nil {
		t.Fatal("expected oauth failure")
	}
	_ = home
}

// Given --db pointing under a regular file, When config list runs,
// Then it fails with the settings open error.
func TestConfigOpenError(t *testing.T) {
	home := t.TempDir()
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if err := execCmd(t, "--db", filepath.Join(blocker, "woca.db"), "config", "list"); err == nil {
		t.Fatal("expected settings open error")
	}
}

// Given a pause with two pending subagent approval cards, When the
// handler walks the cards, Then multiple cards answer one y/n each as
// the NS-keyed map (non-interactive failing every card closed) and a
// single card answers as the plain scalar.
func TestInterruptHandlerMultiCard(t *testing.T) {
	var stderr bytes.Buffer
	cards := []agent.PauseCard{
		{NS: "subagent:researcher-ad33:se1", Value: agent.ApprovalRequest{Asks: []agent.Ask{
			{CallID: "w1", ToolName: "Write", Reason: "writes a.txt", Origin: "researcher"},
		}}},
		{NS: "subagent:coder-77aa:se2", Value: agent.ApprovalRequest{Asks: []agent.Ask{
			{CallID: "w2", ToolName: "Write", Reason: "writes b.txt", Origin: "coder"},
		}}},
	}

	// Interactive: y for the first card, n for the second.
	h := interruptHandler(bufio.NewReader(strings.NewReader("y\nn\n")), true, &stderr)
	v, err := h(context.Background(), cards)
	if err != nil {
		t.Fatal(err)
	}
	mp, ok := v.(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("resume value = %#v, want the two-entry NS map", v)
	}
	first, ok := mp["subagent:researcher-ad33:se1"].(agent.ApprovalAnswer)
	if !ok || first.Decisions["w1"].Outcome != agent.OutcomeAllow {
		t.Fatalf("card 1 = %#v, want allow", mp["subagent:researcher-ad33:se1"])
	}
	second, ok := mp["subagent:coder-77aa:se2"].(agent.ApprovalAnswer)
	if !ok || second.Decisions["w2"].Outcome != agent.OutcomeDeny {
		t.Fatalf("card 2 = %#v, want deny", mp["subagent:coder-77aa:se2"])
	}

	// Non-interactive: every card fails closed.
	var stderr2 bytes.Buffer
	h = interruptHandler(bufio.NewReader(strings.NewReader("")), false, &stderr2)
	v, err = h(context.Background(), cards)
	if err != nil {
		t.Fatal(err)
	}
	mp, ok = v.(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("non-interactive resume = %#v", v)
	}
	for key, val := range mp {
		ans, ok := val.(agent.ApprovalAnswer)
		if !ok {
			t.Fatalf("card %s = %#v, want ApprovalAnswer", key, val)
		}
		for _, d := range ans.Decisions {
			if d.Outcome != agent.OutcomeDeny {
				t.Fatalf("card %s decision = %+v, want deny", key, d)
			}
		}
	}

	// Single card: the plain scalar answer.
	h = interruptHandler(bufio.NewReader(strings.NewReader("y\n")), true, &stderr)
	v, err = h(context.Background(), cards[:1])
	if err != nil {
		t.Fatal(err)
	}
	if ans, ok := v.(agent.ApprovalAnswer); !ok || ans.Decisions["w1"].Outcome != agent.OutcomeAllow {
		t.Fatalf("single-card answer = %#v", v)
	}
}
