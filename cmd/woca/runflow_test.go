package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/internal/agent"
	"github.com/projanvil/woca/internal/agentbuild"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/config"
	"github.com/projanvil/woca/internal/runner"
	"github.com/projanvil/woca/internal/session"
	"github.com/projanvil/woca/internal/tools"
)

func TestRunOneShotSuccess(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "Hello from the model")
	opts := baseOpts(t, url)
	opts.Prompt = "say hi"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Hello from the model") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunOneShotJSONOutput(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "structured")
	opts := baseOpts(t, url)
	opts.Prompt = "say hi"
	opts.OutputFormat = "json"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"result"`) || !strings.Contains(out.String(), "structured") {
		t.Fatalf("json output = %q", out.String())
	}
}

func TestRunOneShotStreamJSONOutput(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "streamed")
	opts := baseOpts(t, url)
	opts.Prompt = "say hi"
	opts.OutputFormat = "stream-json"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"type"`) {
		t.Fatalf("stream output = %q", out.String())
	}
}

func TestRunOneShotBadOutputFormat(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "x")
	opts := baseOpts(t, url)
	opts.Prompt = "say hi"
	opts.OutputFormat = "yaml"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected output-format error")
	}
}

func TestRunOneShotModelError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, "http://127.0.0.1:1") // connection refused
	opts.Prompt = "say hi"

	var out, errBuf bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := run(ctx, opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected model error")
	}
}

func TestRunBadLogLevel(t *testing.T) {
	opts := assembly.Options{Options: agentbuild.Options{LogLevel: "bogus", Prompt: "x"}}
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected log-level error")
	}
}

func TestRunResumeLastSession(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	dir := filepath.Join(home, ".woca")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st := session.State{
		Messages: []messages.Message{messages.System("sys"), messages.Human("earlier"), messages.AI("answer")},
		PlanMode: true,
	}
	if err := session.SaveState(filepath.Join(dir, "last-session.jsonl"), st); err != nil {
		t.Fatal(err)
	}

	opts := baseOpts(t, url)
	opts.Resume = "last"
	var out, errBuf bytes.Buffer
	// Stdin at EOF: the REPL exits immediately after restoring history.
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunResumeExplicitPath(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	path := filepath.Join(t.TempDir(), "session.jsonl")
	// Legacy transcript (one message per line): LoadState decodes the first
	// line as an empty State, then run() falls back to session.Load.
	if err := session.Save(path, []messages.Message{messages.Human("legacy hi")}); err != nil {
		t.Fatal(err)
	}

	opts := baseOpts(t, url)
	opts.Resume = path
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunResumeMissing(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, fakeOpenAI(t, "hi"))
	opts.Resume = filepath.Join(t.TempDir(), "nope.jsonl")
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected resume error")
	}
}

func TestRunResumeCheckpointMissing(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, fakeOpenAI(t, "hi"))
	opts.ResumeCheckpoint = "no-such-key"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected resume-checkpoint error")
	}
}

func TestRunREPLFlow(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "REPL answer")
	opts := baseOpts(t, url)

	input := "/help\nhello there\n!echo repl-shell-ok\n/nosuchcmd\n/exit\n"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(input), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "repl-shell-ok") {
		t.Fatalf("shell output missing: %q", combined)
	}
	if !strings.Contains(combined, "Commands:") {
		t.Fatalf("help output missing: %q", combined)
	}
	if !strings.Contains(combined, "unknown command /nosuchcmd") {
		t.Fatalf("unknown-command error missing: %q", combined)
	}
	if !strings.Contains(combined, "REPL answer") {
		t.Fatalf("model answer missing: %q", combined)
	}
}

func TestRunREPLQuit(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, fakeOpenAI(t, "x"))

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("/quit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunREPLSubmitError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	// Unreachable Model: the submit error path prints and keeps the loop.
	opts := baseOpts(t, "http://127.0.0.1:1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var out, errBuf bytes.Buffer
	if err := run(ctx, opts, strings.NewReader("hello\n/exit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBuf.String(), "woca:") {
		t.Fatalf("submit error output = %q", errBuf.String())
	}
}

// fakeOpenAIBackgroundWake scripts the background-loop closure over the real
// Bash run_in_background path: conversation call 1 starts a background
// `sleep 0.1 && echo done-marker`; conversation call 2 (the turn's final
// model call) is held open for 300ms so the shell finishes and queues its
// completion notification in the window AFTER the tool round's mid-turn
// drain (the sleep keeps the shell from racing that drain) and BEFORE the
// turn ends. Every later conversation call only acks with the delivered
// marker when the request body actually carries the queued notification.
// Requests are classified by body: the async tool-use summarizer shares this
// endpoint and must not consume the scripted conversation responses.
// Returns the server URL and the conversation-call counter.
func fakeOpenAIBackgroundWake(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := startHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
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
		text := func(s string) {
			writeChunk(map[string]any{"role": "assistant", "content": s}, nil)
			writeChunk(map[string]any{}, "stop")
		}
		if bytes.Contains(body, []byte("Write a short summary label describing what these tool calls accomplished")) {
			text("started a shell")
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		switch calls.Add(1) {
		case 1:
			writeChunk(map[string]any{
				"role": "assistant",
				"tool_calls": []map[string]any{{
					"index": 0,
					"id":    "call_bg_1",
					"type":  "function",
					"function": map[string]any{
						"name":      "Bash",
						"arguments": `{"command":"sleep 0.1 && echo done-marker","run_in_background":true}`,
					},
				}},
			}, nil)
			writeChunk(map[string]any{}, "tool_calls")
		case 2:
			// Hold the turn's final model call open until the background
			// shell has certainly finished, so its notification is queued
			// before the REPL's post-run wake check. The role chunk goes out
			// first so the stream is never dead air.
			writeChunk(map[string]any{"role": "assistant"}, nil)
			flusher.Flush()
			time.Sleep(300 * time.Millisecond)
			writeChunk(map[string]any{"content": "shell started"}, nil)
			writeChunk(map[string]any{}, "stop")
		default:
			// The continuation turn: proof of delivery is the notification
			// text (tag block + output tail) reaching the model.
			if bytes.Contains(body, []byte("background-task-completed")) && bytes.Contains(body, []byte("done-marker")) {
				text("wake-delivered-done-marker")
			} else {
				text("wake-ran-without-notification")
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	return srv, &calls
}

func TestRunREPLBackgroundWakeContinuation(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url, calls := fakeOpenAIBackgroundWake(t)
	opts := baseOpts(t, url)
	// The Bash run_in_background call must execute, not park on a permission
	// prompt the non-interactive stdin cannot answer.
	opts.SkipPerms = true

	// One typed prompt; the continuation turn must run without new stdin.
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("start the marker shell\n/exit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "⏵ background notification") {
		t.Fatalf("wake marker missing (model calls = %d): %q", calls.Load(), combined)
	}
	if !strings.Contains(combined, "wake-delivered-done-marker") {
		t.Fatalf("done-marker not delivered in the continuation turn: %q", combined)
	}
	if strings.Contains(combined, "wake-ran-without-notification") {
		t.Fatalf("continuation ran without the notification: %q", combined)
	}
	// Exactly one user turn (two model calls: tool round + final text) plus
	// one continuation call — no extra prompts consumed.
	if got := calls.Load(); got != 3 {
		t.Fatalf("model calls = %d, want 3", got)
	}
}

// replDelayLimiter pauses before each model call and signals entered once
// the first call is in flight, so a test can queue a notification strictly
// after the run-start prepend and strictly before the run ends.
type replDelayLimiter struct {
	d       time.Duration
	entered chan struct{}
	once    sync.Once
}

func (l *replDelayLimiter) Acquire(ctx context.Context, _ bool) (bool, error) {
	l.once.Do(func() { close(l.entered) })
	select {
	case <-time.After(l.d):
		return true, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// TestREPLContinuationIgnoresQuietNotifications pins D1 on the line REPL: a
// Quiet item (a user stop) landing mid-turn must not start a continuation
// turn — no wake banner, nothing drained — it waits for the next typed
// prompt.
func TestREPLContinuationIgnoresQuietNotifications(t *testing.T) {
	reg := tools.NewRegistry(t.TempDir())
	limiter := &replDelayLimiter{d: 300 * time.Millisecond, entered: make(chan struct{})}
	a, err := agent.New(agent.Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok")), language.WithRateLimiter(limiter)),
		Registry:       reg,
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	loop := newREPLLoop(runner.New(a, nil, nil), nil, strings.NewReader(""), &out, &errBuf, a, nil, true, 0)
	go func() {
		// Mid-turn, inside the held model call (the run-start prepend has
		// already run): a user stop completes while the REPL turn is busy.
		<-limiter.entered
		a.QueueQuietNotificationFor("", "background-task-completed",
			"Background shell 1 was killed by the user: npm run dev")
	}()
	loop.submit(t.Context(), "hello")
	if strings.Contains(out.String(), "background notification") {
		t.Fatalf("quiet notification started a continuation turn: %q", out.String())
	}
	if got := a.QueuedInputCountFor(""); got != 1 {
		t.Fatalf("queued items after submit = %d, want 1 (kept for the next typed prompt)", got)
	}
	if got := a.WakeableCountFor(""); got != 0 {
		t.Fatalf("wakeable items = %d, want 0", got)
	}
}

func TestRunREPLInitPrompt(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "init done")
	opts := baseOpts(t, url)
	opts.Workdir = t.TempDir()

	// /init hands back a prompt that is submitted as a full agent turn.
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("/init AGENTS.md\n/exit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunSessionStartHookFeedback(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "ok")
	workdir := t.TempDir()
	opts := baseOpts(t, url)
	opts.Workdir = workdir

	// Project-level SessionStart hook with feedback output.
	hooksDir := filepath.Join(workdir, ".woca")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hooksJSON := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo session-start-feedback"}]}]}}`
	if err := os.WriteFile(filepath.Join(hooksDir, "settings.json"), []byte(hooksJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("/exit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunREPLCommands(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "cmd-ok")
	opts := baseOpts(t, url)

	input := strings.Join([]string{
		"/model other-model",
		"/thinking 2048",
		"/quota",
		"/theme dark",
		"/theme no-such-theme",
		"/vim",
		"/vim",
		"/settings",
		"/settings help",
		"/settings get provider",
		"/settings set provider openai",
		"/settings set memory-engine none",
		"/settings set no-such-key x",
		"/memory",
		"/undo",
		"/redo",
		"/cost",
		"/context",
		"/permissions",
		"/permissions bypassPermissions",
		"/status",
		"/clear",
		"/agents",
		"run the model please",
		"/exit",
	}, "\n") + "\n"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(input), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	combined := out.String() + errBuf.String()
	for _, want := range []string{"cmd-ok", "woca", "provider"} {
		if !strings.Contains(combined, want) {
			t.Errorf("missing %q in REPL output", want)
		}
	}
}

func TestRunREPLDebugLog(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "dbg")
	opts := baseOpts(t, url)
	opts.DebugLog = true

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("/exit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	// The observability log directory exists under the isolated home.
	if _, err := os.Stat(filepath.Join(home, ".woca", "logs")); err != nil {
		t.Fatalf("obs log dir: %v", err)
	}
}

func TestRunREPLModelFromSettingsAndMemory(t *testing.T) {
	isolateEnv(t)
	// No provider flag: the model factory resolves from live settings. The
	// default memory engine (ladym) is built so /memory lists it.
	url := fakeOpenAI(t, "mem-ok")
	opts := assembly.Options{Options: agentbuild.Options{APIKey: "k", BaseURL: url, Workdir: t.TempDir()}}

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader("/model other\n/memory\n/quit\n"), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

func TestRunResumeCheckpointSuccess(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAIToolFlow(t, "resumed and approved")
	ckptDir := t.TempDir()

	// Run one: the model asks to write a file; non-interactive mode denies
	// and the turn completes, leaving the checkpoint file behind.
	opts := baseOpts(t, url)
	opts.Prompt = "write a note"
	opts.CheckpointDir = ckptDir
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	// The upstream sqlite saver persists to <dir>/checkpoints.db; the
	// resumable thread id is printed on stderr when a checkpoint dir is set.
	var key string
	for line := range strings.SplitSeq(errBuf.String(), "\n") {
		if after, ok := strings.CutPrefix(line, "checkpoint thread: "); ok {
			key = strings.TrimSpace(after)
		}
	}
	if key == "" {
		t.Fatalf("no checkpoint thread printed (stderr = %q)", errBuf.String())
	}

	// Run two: resume the checkpoint, approve the write, JSON output. The
	// model only needs to produce the final text now.
	opts2 := baseOpts(t, fakeOpenAI(t, "resumed and approved"))
	opts2.CheckpointDir = ckptDir
	opts2.ResumeCheckpoint = key
	opts2.ResumeValue = "y"
	opts2.OutputFormat = "json"
	var out2, errBuf2 bytes.Buffer
	if err := run(t.Context(), opts2, strings.NewReader(""), &out2, &errBuf2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), "resumed and approved") {
		t.Fatalf("resume output = %q", out2.String())
	}
}

func TestRunResumeLegacyCorrupt(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	path := filepath.Join(t.TempDir(), "bad.jsonl")
	// The first object decodes as an empty State; the second line is not a
	// message, so the legacy fallback load fails.
	if err := os.WriteFile(path, []byte("{}\nnot-json-at-all\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := baseOpts(t, fakeOpenAI(t, "hi"))
	opts.Resume = path
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected legacy resume error")
	}
}

func TestRunResumeDecodeError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	path := filepath.Join(t.TempDir(), "garbage.jsonl")
	// The file does not start with a JSON object, so LoadState's decode of
	// the first value fails.
	if err := os.WriteFile(path, []byte("garbage-not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := baseOpts(t, fakeOpenAI(t, "hi"))
	opts.Resume = path
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected resume decode error")
	}
}

func TestRunBuildAgentError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, fakeOpenAI(t, "hi"))
	opts.Provider = "nope"
	opts.Prompt = "x"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected buildAgent error")
	}
}

func TestRunOneShotToolTurnsJSON(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	// The model requests a Write; non-interactive mode denies it, producing
	// a tool result message, then finishes with text.
	url := fakeOpenAIToolFlow(t, "after tool")
	opts := baseOpts(t, url)
	opts.Prompt = "write a note"
	opts.OutputFormat = "json"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "after tool") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunWebSearchBackendError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	// --search-api registers the WebSearch tool with the custom backend; the
	// model calls it and the unreachable search endpoint surfaces as an
	// error result (then the turn completes).
	url := fakeOpenAICustomToolFlow(t, "WebSearch", `{"query":"anything"}`, "search failed but ok")
	opts := baseOpts(t, url)
	opts.Prompt = "search the web"
	opts.SearchAPI = "http://127.0.0.1:1/{q}"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "search failed but ok") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunWebSearchBackendSuccess(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	// A working search endpoint: the WebSearch backend formats results.
	search := startHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{"title":"Answer","url":"https://example.com/a","snippet":"the answer"}]}`)
	})
	url := fakeOpenAICustomToolFlow(t, "WebSearch", `{"query":"meaning"}`, "searched fine")
	opts := baseOpts(t, url)
	opts.Prompt = "search the web"
	opts.SearchAPI = search + "/search?q={q}"

	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "searched fine") {
		t.Fatalf("output = %q", out.String())
	}
}
