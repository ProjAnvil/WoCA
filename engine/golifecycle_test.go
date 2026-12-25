package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// capturingAnthropic answers every /v1/messages call with a one-line
// completion while recording each request body (the composition checks
// read the prompt back out of the captured bodies).
func capturingAnthropic(t *testing.T) (srvURL string, bodies func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello from fake"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// lifecyclePlugin implements the Go lifecycle capabilities in any
// combination (mutex-guarded: ObserveResponse fires on a detached
// goroutine).
type lifecyclePlugin struct {
	transform func(prompt string) (string, error)

	mu            sync.Mutex
	responses     []string
	started       int
	ended         []string
	subStarted    []string
	subStopped    []string
	notifications []string
}

func (p *lifecyclePlugin) Name() string { return "lifecycle" }

func (p *lifecyclePlugin) TransformPrompt(_ context.Context, prompt string) (string, error) {
	if p.transform == nil {
		return prompt, nil
	}
	return p.transform(prompt)
}

func (p *lifecyclePlugin) SessionStarted(context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started++
}

func (p *lifecyclePlugin) SessionEnded(_ context.Context, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = append(p.ended, reason)
}

func (p *lifecyclePlugin) ObserveResponse(_ context.Context, response string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.responses = append(p.responses, response)
}

func (p *lifecyclePlugin) SubagentStarted(_ context.Context, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subStarted = append(p.subStarted, name)
}

func (p *lifecyclePlugin) SubagentStopped(_ context.Context, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subStopped = append(p.subStopped, name)
}

func (p *lifecyclePlugin) Notified(_ context.Context, message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notifications = append(p.notifications, message)
}

func (p *lifecyclePlugin) snapshot() (responses []string, started int, ended []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.responses...), p.started, append([]string(nil), p.ended...)
}

// engineTestOptions builds the common Query posture against a fake
// Anthropic endpoint (workdir passed separately: the compose test pins
// its own settings-carrying directory).
func engineTestOptions(url string, ps ...Plugin) []Option {
	return []Option{
		WithProvider("anthropic"),
		WithModel("claude-sonnet-4-5"),
		WithAPIKey("test-key"),
		WithBaseURL(url),
		WithPlugins(ps...),
	}
}

func mustTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "engine-lifecycle-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// TestQueryRewritesPromptViaPromptTransformer: given a PromptTransformer
// plugin (UserPromptSubmit's Go twin),
// When Query runs a turn,
// Then the model request carries the transformed prompt — the rewrite
// happened before the model saw it — and the turn still succeeds.
func TestQueryRewritesPromptViaPromptTransformer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, bodies := capturingAnthropic(t)
	p := &lifecyclePlugin{transform: func(prompt string) (string, error) {
		return "transformed: " + prompt, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "say hi", append(engineTestOptions(url, p), WithWorkdir(mustTempDir(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	var res *Result
	for ev := range s.Events() {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("result = %+v", res)
	}
	seen := bodies()
	if len(seen) == 0 || !strings.Contains(seen[0], "transformed: say hi") {
		t.Fatalf("first request body missing the transformed prompt: %v", seen)
	}
}

// TestPromptTransformerComposesWithShellHook: given both a
// PromptTransformer plugin and a shell UserPromptSubmit hook (project
// settings) ,
// When Query runs a turn,
// Then the transformer rewrites first and the shell hook's stdout is
// prepended to the already-transformed prompt — both effects reach the
// model in that order.
func TestPromptTransformerComposesWithShellHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	workdir := mustTempDir(t)
	if err := os.MkdirAll(filepath.Join(workdir, ".woca"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks": {"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "printf shell-feedback"}]}]}}`
	if err := os.WriteFile(filepath.Join(workdir, ".woca", "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}

	url, bodies := capturingAnthropic(t)
	p := &lifecyclePlugin{transform: func(prompt string) (string, error) {
		return "transformed: " + prompt, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	opts := append(engineTestOptions(url, p), WithWorkdir(workdir))
	s, err := Query(ctx, "say hi", opts...)
	if err != nil {
		t.Fatal(err)
	}
	var res *Result
	for ev := range s.Events() {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("result = %+v", res)
	}
	seen := bodies()
	if len(seen) == 0 {
		t.Fatal("no model request captured")
	}
	shellIdx := strings.Index(seen[0], "shell-feedback")
	goIdx := strings.Index(seen[0], "transformed: say hi")
	if shellIdx < 0 || goIdx < 0 {
		t.Fatalf("request body lacks the composed prompt (shell=%d go=%d): %s", shellIdx, goIdx, seen[0])
	}
	if shellIdx > goIdx {
		t.Fatalf("shell feedback must be prepended to the transformed prompt, got shell@%d > go@%d", shellIdx, goIdx)
	}
}

// TestPromptTransformerErrorSurfacesAsTurnError: given a
// PromptTransformer that fails,
// When Query runs the turn,
// Then the turn errors with the transformer's message (the prompt never
// silently runs untransformed) and the model is never called.
func TestPromptTransformerErrorSurfacesAsTurnError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, bodies := capturingAnthropic(t)
	p := &lifecyclePlugin{transform: func(string) (string, error) {
		return "", fmt.Errorf("prompt transformer rejected")
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "say hi", append(engineTestOptions(url, p), WithWorkdir(mustTempDir(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	var res *Result
	for ev := range s.Events() {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || !res.IsError {
		t.Fatalf("result = %+v, want an error result", res)
	}
	if !strings.Contains(res.ErrorText, "prompt transformer rejected") {
		t.Fatalf("error text = %q, want the transformer's failure", res.ErrorText)
	}
	if n := len(bodies()); n != 0 {
		t.Fatalf("model requests = %d, want 0 (the turn failed before the run)", n)
	}
}

// TestSessionLifecycleObserversFireAtOpenAndClose: given a
// SessionLifecycleObserver plugin,
// When a NewSession session runs one turn and closes,
// Then SessionStarted fires exactly once at open (right after the shell
// SessionStart hooks) and SessionEnded exactly once at Close with the
// "engine-session" reason.
func TestSessionLifecycleObserversFireAtOpenAndClose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, _ := capturingAnthropic(t)
	p := &lifecyclePlugin{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := NewSession(ctx, append(engineTestOptions(url, p), WithWorkdir(mustTempDir(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	if _, started, _ := p.snapshot(); started != 1 {
		t.Fatalf("SessionStarted count after open = %d, want 1", started)
	}
	evs, err := s.Ask(ctx, "say hi")
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	if _, _, ended := p.snapshot(); len(ended) != 0 {
		t.Fatalf("SessionEnded before Close = %v, want none", ended)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_, started, ended := p.snapshot()
	if started != 1 {
		t.Fatalf("SessionStarted count = %d, want exactly 1", started)
	}
	if len(ended) != 1 || ended[0] != "engine-session" {
		t.Fatalf("SessionEnded reasons = %v, want [engine-session]", ended)
	}
}

// TestQuerySessionObserverEndsOneShot: given a SessionLifecycleObserver
// plugin,
// When the one-shot Query form drains,
// Then SessionEnded fires once with the "oneshot" reason (the session
// ends with its single turn, not at Close).
func TestQuerySessionObserverEndsOneShot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, _ := capturingAnthropic(t)
	p := &lifecyclePlugin{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "say hi", append(engineTestOptions(url, p), WithWorkdir(mustTempDir(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	for range s.Events() {
	}
	_, started, ended := p.snapshot()
	if started != 1 || len(ended) != 1 || ended[0] != "oneshot" {
		t.Fatalf("started=%d ended=%v, want 1 / [oneshot]", started, ended)
	}
}

// TestQueryResponseObserverSeesModelReply: given a plugin implementing
// the agent-side ResponseObserver capability,
// When Query runs through the full sdk assembly,
// Then ObserveResponse fires with the sampled reply text — the
// engine-level plugin extraction feeds the agent's PostSampling twin.
func TestQueryResponseObserverSeesModelReply(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, _ := capturingAnthropic(t)
	p := &lifecyclePlugin{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := Query(ctx, "say hi", append(engineTestOptions(url, p), WithWorkdir(mustTempDir(t)))...)
	if err != nil {
		t.Fatal(err)
	}
	for range s.Events() {
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		responses, _, _ := p.snapshot()
		if len(responses) == 1 {
			if responses[0] != "hello from fake" {
				t.Fatalf("observed response = %q", responses[0])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("ObserveResponse never fired")
}

// TestLifecycleCapabilityExtraction: given plugins implementing the Go
// lifecycle capabilities next to a name-only plugin,
// When the option assembly extracts the capability views,
// Then every family picks up exactly its implementing plugin (the
// toolGuardsOf pattern) and the name-only one joins no view.
func TestLifecycleCapabilityExtraction(t *testing.T) {
	ps := []Plugin{&lifecyclePlugin{}, nameOnlyPlugin{}}
	if got := promptTransformersOf(ps); len(got) != 1 {
		t.Fatalf("promptTransformersOf = %d, want 1", len(got))
	}
	if got := sessionLifecycleObserversOf(ps); len(got) != 1 {
		t.Fatalf("sessionLifecycleObserversOf = %d, want 1", len(got))
	}
	if got := responseObserversOf(ps); len(got) != 1 {
		t.Fatalf("responseObserversOf = %d, want 1", len(got))
	}
	if got := subagentLifecycleObserversOf(ps); len(got) != 1 {
		t.Fatalf("subagentLifecycleObserversOf = %d, want 1", len(got))
	}
	if got := notificationObserversOf(ps); len(got) != 1 {
		t.Fatalf("notificationObserversOf = %d, want 1", len(got))
	}
}
