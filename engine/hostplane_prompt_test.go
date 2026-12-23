// Batch-2 behavior tests: the prompt plane (spec §3) and the rounds cap
// (§6.4) against the real assembly over a fake provider.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// captureAnthropic serves one text turn while recording every request's
// system block and message count.
func captureAnthropic(t *testing.T, replies func(call int64) string) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []capturedRequest
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			System   string            `json:"system"`
			Messages []json.RawMessage `json:"messages"`
			Tools    []json.RawMessage `json:"tools"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		seen = append(seen, capturedRequest{System: req.System, Messages: len(req.Messages), Tools: len(req.Tools)})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, replies(calls.Add(1)))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), seen...)
	}
}

type capturedRequest struct {
	System   string
	Messages int
	Tools    int
}

func textReply(text string) string {
	return fmt.Sprintf(`event: message_start
data: {"type":"message_start","message":{"id":"msg_x","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}

event: content_block_stop
data: {"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`, text)
}

// TestStaticPromptVerbatim is the RED-GREEN TARGET (spec §3): Given
// StaticPrompt with a marked host text, When the ask runs, Then the
// request carries exactly that text, byte for byte — no harness banner,
// no skill preamble.
func TestStaticPromptVerbatim(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	marker := "MARKER-host-prompt-9f3a You are the Corpit procurement agent."
	srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithSystemPromptFrom(StaticPrompt(marker)),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "hi")
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	reqs := requests()
	if len(reqs) == 0 {
		t.Fatal("no provider request captured")
	}
	if reqs[0].System != marker {
		t.Fatalf("system prompt not verbatim:\n got: %q\nwant: %q", reqs[0].System, marker)
	}
}

// TestHostPromptPerTurnOrdinal: Given a host prompt function, When two
// turns run, Then it is called once per turn with the run ctx and the
// 1-based turn ordinal ([1 2]) — never cached — and each verbatim prompt
// reaches the provider.
func TestHostPromptPerTurnOrdinal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })

	var mu sync.Mutex
	var turns []int
	prompt := hostPromptFunc(func(ctx context.Context, req PromptRequest) string {
		if ctx == nil {
			t.Error("ForTurn received a nil ctx")
		}
		mu.Lock()
		turns = append(turns, req.Turn)
		mu.Unlock()
		return fmt.Sprintf("turn-%d", req.Turn)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithSystemPromptFrom(prompt),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []string{"one", "two"} {
		evs, err := s.Ask(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		for range evs {
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(turns) != 2 || turns[0] != 1 || turns[1] != 2 {
		t.Fatalf("ForTurn turns = %v, want [1 2]", turns)
	}
	// The verbatim prompts reached the provider, one per turn.
	reqs := requests()
	if len(reqs) < 2 {
		t.Fatalf("captured %d requests, want >= 2", len(reqs))
	}
	if reqs[0].System != "turn-1" || reqs[1].System != "turn-2" {
		t.Fatalf("per-turn prompts not verbatim: %q / %q", reqs[0].System, reqs[1].System)
	}
}

type hostPromptFunc func(ctx context.Context, req PromptRequest) string

func (f hostPromptFunc) ForTurn(ctx context.Context, req PromptRequest) string { return f(ctx, req) }

// TestPromptBridgeRouting: Given AppendTo(DefaultPrompt, extra),
// StaticPrompt, and WithSystemPrompt(string), When buildOptions routes
// each, Then AppendTo keeps the cached native path (ExtraPrompt set, no
// override — the v0.1 append semantics), anything else takes the
// verbatim override, and WithSystemPrompt compiles to the append form.
func TestPromptBridgeRouting(t *testing.T) {
	o := Options{Model: DefaultAnthropic, Prompt: AppendTo(DefaultPrompt{}, "be brief")}
	bo, err := o.buildOptions("go")
	if err != nil {
		t.Fatal(err)
	}
	if bo.ExtraPrompt != "be brief" || bo.PromptOverride != nil {
		t.Fatalf("AppendTo(DefaultPrompt) must keep the native path: ExtraPrompt=%q override=%T", bo.ExtraPrompt, bo.PromptOverride)
	}

	o = Options{Model: DefaultAnthropic, Prompt: StaticPrompt("x")}
	bo, err = o.buildOptions("go")
	if err != nil {
		t.Fatal(err)
	}
	if bo.PromptOverride == nil || bo.ExtraPrompt != "" {
		t.Fatalf("StaticPrompt must take the override path: override set=%t ExtraPrompt=%q", bo.PromptOverride != nil, bo.ExtraPrompt)
	}

	// WithSystemPrompt(string) compiles to the append form.
	o = Options{Model: DefaultAnthropic}
	WithSystemPrompt("extra")(&o)
	if _, ok := o.Prompt.(appendedPrompt); !ok {
		t.Fatalf("WithSystemPrompt must compile to AppendTo, got %T", o.Prompt)
	}
}

// toolLoopAnthropic answers every call with a TodoWrite tool_use (a
// CatMeta tool the headless default allows) — an endless tool loop.
func toolLoopAnthropic(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_%d","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_%d","name":"TodoWrite"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"todos\":[]}"}}

event: content_block_stop
data: {"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":10,"output_tokens":5}}

event: message_stop
data: {"type":"message_stop"}

`, n, n)
	}))
}

// TestMaxToolRoundsErrorResult is the RED-GREEN TARGET (spec §6.4):
// Given a model stuck in an endless tool loop under WithMaxToolRounds(3),
// When the run exhausts the cap, Then the result is an ERROR with the
// max_rounds_reached subtype.
func TestMaxToolRoundsErrorResult(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := toolLoopAnthropic(t)

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMaxToolRounds(3),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "loop forever via TodoWrite")
	if err != nil {
		t.Fatal(err)
	}
	var res *Result
	for ev := range evs {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	if !res.IsError {
		t.Fatalf("rounds cap must be an error result, got %+v", res)
	}
	if res.Subtype != "max_rounds_reached" {
		t.Fatalf("subtype = %q, want max_rounds_reached", res.Subtype)
	}
	if !strings.Contains(strings.ToLower(res.ErrorText), "recursion") {
		t.Logf("error text: %s", res.ErrorText) // informative; subtype is the contract
	}
}

// TestAgentSpecCompile: Given an AgentSpec with model, prompt, tools,
// permission, and limits, When Compile produces its options and they are
// applied, Then the Options carry exactly what the spec describes.
func TestAgentSpecCompile(t *testing.T) {
	spec := AgentSpec{
		Name:       "corpit-procurement",
		Model:      ModelSpec{Name: "glm-4.7", Provider: "glm", APIKey: "k", FallbackModel: "glm-4.6"},
		Prompt:     StaticPrompt("full prompt"),
		Tools:      []ToolDecl{UseBuiltin("Bash")},
		Permission: PermissionSpec{Mode: "default"},
		Limits:     LimitsSpec{MaxTurns: 12, MaxToolRounds: 5, OutputTokenBudget: 9000},
	}
	var o Options
	WithModelSpec(DefaultAnthropic)(&o)
	for _, fn := range spec.Compile() {
		fn(&o)
	}
	if o.Model.Name != "glm-4.7" || o.Model.FallbackModel != "glm-4.6" {
		t.Errorf("model: %+v", o.Model)
	}
	if _, ok := o.Prompt.(staticPrompt); !ok || o.Prompt.ForTurn(t.Context(), PromptRequest{}) != "full prompt" {
		t.Errorf("prompt: %T", o.Prompt)
	}
	if len(o.Tools) != 1 || o.Tools[0].BuiltinName != "*" || len(o.Tools[0].Omit) != 1 || o.Tools[0].Omit[0] != "Bash" {
		t.Errorf("tools: %+v", o.Tools)
	}
	if o.Limits != (LimitsSpec{MaxTurns: 12, MaxToolRounds: 5, OutputTokenBudget: 9000}) {
		t.Errorf("limits: %+v", o.Limits)
	}
	if o.Permission.Mode != "default" {
		t.Errorf("permission: %+v", o.Permission)
	}
}
