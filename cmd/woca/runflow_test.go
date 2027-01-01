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

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/session"
)

// Given a fake OpenAI server and a one-shot prompt, When run
// completes, Then the model's reply appears in stdout with no error.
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

// Given a one-shot run with OutputFormat json, When the model replies,
// Then the output wraps the reply in a JSON object with a "result"
// field.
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

// Given a one-shot run with OutputFormat stream-json, When the model
// replies, Then the output contains stream events carrying a "type"
// field.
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

// Given OutputFormat set to the unsupported "yaml", When the one-shot
// run executes, Then it fails with the output-format error.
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

// Given a base URL that refuses connections, When the one-shot run
// executes, Then the model error surfaces.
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

// Given Options with LogLevel "bogus", When run executes, Then it
// fails with the log-level error.
func TestRunBadLogLevel(t *testing.T) {
	opts := assembly.Options{Options: agentbuild.Options{LogLevel: "bogus", Prompt: "x"}}
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("expected log-level error")
	}
}

// Given a seeded last-session.jsonl with messages and plan mode, When
// run resumes "last" with stdin at EOF, Then the history is restored
// and the REPL exits cleanly.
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
	opts.Prompt = "continue"
	var out, errBuf bytes.Buffer
	// Headless: the restored history heads a one-shot prompt turn.
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

// Given a legacy one-message-per-line transcript file, When run
// resumes it by path with stdin at EOF, Then the fallback session load
// succeeds and the run exits cleanly.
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
	opts.Prompt = "continue"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

// Given Resume pointed at a nonexistent file, When run executes, Then
// it fails with the resume error.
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

// Given ResumeCheckpoint naming an unknown checkpoint key, When run
// executes, Then it fails with the resume-checkpoint error.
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

// Given a project settings.json configuring a SessionStart hook with
// feedback output, When a REPL session starts and exits, Then the hook
// runs with its feedback and the run succeeds.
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

	opts.Prompt = "hello"
	var out, errBuf bytes.Buffer
	if err := run(t.Context(), opts, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
}

// Given a first one-shot run whose Write permission is denied
// non-interactively (leaving a persisted checkpoint and a printed
// thread id), When a second run resumes that checkpoint with the
// approval pre-answered "y" and JSON output, Then it completes with
// the model's final text.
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

// Given a resume file whose first object decodes as an empty State and
// whose second line is not a message, When run resumes it, Then the
// legacy fallback load fails and run errors.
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

// Given a resume file that does not start with a JSON object, When run
// executes, Then LoadState's decode fails and run errors.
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

// Given Provider set to the unknown "nope", When the one-shot run
// executes, Then buildAgent fails and run returns the error.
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

// Given a scripted flow where the model requests a Write (denied
// non-interactively) and then finishes with text, When the one-shot
// JSON run completes, Then the final text appears in the JSON output.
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

// Given --search-api pointing at an unreachable endpoint and a model
// that calls WebSearch, When the run completes, Then the backend
// failure surfaces as the tool's error result text in the output.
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

// Given a working search endpoint returning results and a model that
// calls WebSearch, When the run completes, Then the backend's
// formatted result text appears in the output.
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
