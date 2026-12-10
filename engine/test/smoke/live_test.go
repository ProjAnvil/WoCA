//go:build live

// Package smoke is the engine's live smoke suite: it exercises a REAL
// model over a REAL API — connectivity, an actual tool-calling round trip
// (the model decides to call a tool, the harness executes it, the result
// returns to the model, the turn finishes), and usage accounting — the
// whole engine/session/Ask pipeline against the provider.
//
// It is gated behind the `live` build tag so it never runs in CI or local
// suites (it costs tokens and needs credentials); opt in explicitly:
//
//	make live-test                                  # uses the first key it finds
//	LIVE_PROVIDER=deepseek make live-test           # pin a provider
//	OPENAI_API_KEY=sk-... LIVE_MODEL=gpt-4o make live-test
//
// Environment:
//
//	LIVE_PROVIDER   anthropic | openai | glm | deepseek (default: inferred
//	                from whichever *_API_KEY is set; anthropic when several)
//	LIVE_MODEL      model override (default: the provider's woca default)
//	LIVE_BASE_URL   base-url override (gateways; semantics = --base-url)
//	<PROVIDER>_API_KEY   the credential (ANTHROPIC_API_KEY, OPENAI_API_KEY,
//	                GLM_API_KEY, DEEPSEEK_API_KEY)
//
// Every test skips (not fails) when no credential is configured.
package smoke_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/engine/tools"
)

type liveConfig struct {
	provider string
	apiKey   string
	model    string
	baseURL  string
}

// loadDotEnv reads KEY=VALUE lines from the suite's .env (or the repo
// root's) into the real environment — never overriding variables already
// set. This is what makes `cp .env.template .env` the whole setup.
func loadDotEnv(t *testing.T) {
	t.Helper()
	for _, path := range []string{".env", "../../../.env"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if k != "" && os.Getenv(k) == "" && v != "" {
				os.Setenv(k, v)
			}
		}
		return
	}
}

// liveConfigFromEnv resolves the provider credential; ok=false when none is
// configured (skip posture — a missing key is not a failure).
func liveConfigFromEnv(t *testing.T) (liveConfig, bool) {
	t.Helper()
	loadDotEnv(t)
	c := liveConfig{
		model:    os.Getenv("LIVE_MODEL"),
		baseURL:  os.Getenv("LIVE_BASE_URL"),
		provider: os.Getenv("LIVE_PROVIDER"),
	}
	// Per-provider model overrides map onto LIVE_MODEL when unset.
	if c.model == "" {
		c.model = os.Getenv(strings.ToUpper(c.provider) + "_MODEL")
	}
	keys := map[string]string{
		"anthropic": os.Getenv("ANTHROPIC_API_KEY"),
		"openai":    os.Getenv("OPENAI_API_KEY"),
		"glm":       os.Getenv("GLM_API_KEY"),
		"deepseek":  os.Getenv("DEEPSEEK_API_KEY"),
	}
	// The generic block's key fills whichever provider is selected.
	if k := os.Getenv("LIVE_API_KEY"); k != "" {
		keys[c.provider] = firstNonEmpty(keys[c.provider], k)
	}
	if c.provider == "" {
		for _, p := range []string{"anthropic", "deepseek", "openai", "glm"} {
			if keys[p] != "" {
				c.provider = p
				break
			}
		}
	}
	if c.provider == "" || keys[c.provider] == "" {
		return c, false
	}
	c.apiKey = keys[c.provider]
	return c, true
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// newLiveEngine assembles the engine against the real provider.
func newLiveEngine(t *testing.T) *engine.Engine {
	t.Helper()
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured: fill in engine/test/smoke/.env (cp .env.template .env) or export a *_API_KEY")
	}
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(8),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	dir := t.TempDir()
	opts = append(opts, engine.WithWorkdir(dir))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	engWorkdirDir = dir
	return eng
}

// engWorkdirDir records the live engine's workdir (tests run serially per
// package); engWorkdir hands it to file-plane assertions.
var engWorkdirDir string

func engWorkdir() string { return engWorkdirDir }

func randUint32() uint32 { return rand.Uint32() }

// drain consumes one turn's stream, recording tool-call rounds and the
// terminal result.
type turn struct {
	toolCalls []string // tool names the assistant called
	toolSeen  []string // substrings observed in tool-result messages
	result    *engine.Result
	sawUsage  bool
}

func runTurn(t *testing.T, s *engine.Session, prompt string) turn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	evs, err := s.Ask(ctx, prompt)
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	var tr turn
	for ev := range evs {
		switch ev.Type {
		case engine.EventAssistant:
			if ev.Message != nil {
				for _, tc := range ev.Message.ToolCalls {
					tr.toolCalls = append(tr.toolCalls, tc.Name)
				}
			}
		case engine.EventUser: // tool results surface as user-role events
			if ev.Message != nil {
				tr.toolSeen = append(tr.toolSeen, ev.Message.Content)
			}
		case engine.EventResult:
			tr.result = ev.Result
		}
	}
	if tr.result == nil {
		t.Fatal("no result event")
	}
	return tr
}

// TestLiveChatAndUsage pins the baseline: a plain question goes through the
// real model and reports non-zero token usage.
func TestLiveChatAndUsage(t *testing.T) {
	eng := newLiveEngine(t)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tr := runTurn(t, s, "Reply with exactly the word: pong")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	if !strings.Contains(strings.ToLower(tr.result.Text), "pong") {
		t.Fatalf("reply = %q, want pong", tr.result.Text)
	}
	if tr.result.Usage.InputTokens == 0 || tr.result.Usage.OutputTokens == 0 {
		t.Fatalf("usage = %+v, want non-zero input+output (a real API reports tokens)", tr.result.Usage)
	}
	t.Logf("provider reply: %q (usage in=%d out=%d)",
		tr.result.Text, tr.result.Usage.InputTokens, tr.result.Usage.OutputTokens)
}

// TestLiveToolCallingRoundTrip is the core proof: the model is instructed to
// run a unique marker through a tool; the harness executes it; the marker
// comes back through the tool result into the final answer. A passing run
// means model → tool decision → harness execution → result-to-model → final
// reply all worked against the real provider.
func TestLiveToolCallingRoundTrip(t *testing.T) {
	eng := newLiveEngine(t)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("engine-live-%08x", rand.Uint32())
	tr := runTurn(t, s,
		"Use the Bash tool to run exactly: echo "+marker+
			" — then reply with the command's output verbatim and nothing else.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	// 1) The model actually decided to call a tool.
	if len(tr.toolCalls) == 0 {
		t.Fatalf("no tool calls in the stream — the model never used a tool (reply: %q)", tr.result.Text)
	}
	sawBash := false
	for _, name := range tr.toolCalls {
		if name == "Bash" {
			sawBash = true
		}
	}
	if !sawBash {
		t.Fatalf("tool calls = %v, want Bash among them", tr.toolCalls)
	}
	// 2) The harness executed it and the marker flowed through the tool result.
	joined := strings.Join(tr.toolSeen, "\n")
	if !strings.Contains(joined, marker) {
		t.Fatalf("marker %q missing from tool results (got: %.200s)", marker, joined)
	}
	// 3) The marker reached the model and the final answer carries it.
	if !strings.Contains(tr.result.Text, marker) {
		t.Fatalf("final reply does not carry the marker (reply: %q)", tr.result.Text)
	}
	t.Logf("tool round trip verified: %v -> marker %q echoed by the model", tr.toolCalls, marker)
}

// TestLiveHostToolInjection runs a tool-calling round trip through a
// HOST-supplied tool (WithTools): the engine's host-facing extension
// surface against a real model. The host tool stamps a secret the model
// cannot know unless it actually called the injected function.
func TestLiveHostToolInjection(t *testing.T) {
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured: fill in engine/test/smoke/.env (cp .env.template .env) or export a *_API_KEY")
	}
	secret := fmt.Sprintf("host-secret-%08x", rand.Uint32())
	hostTool, err := coretools.FromFunc("GetEngineSecret", "Reveal this engine instance's secret phrase. No arguments.",
		func(_ context.Context, _ struct{}) (coretools.Result, error) {
			return coretools.Result{Content: secret}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithWorkdir(t.TempDir()),
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithMaxTurns(8),
		engine.WithTools(engine.HostTool(hostTool, tools.CatRead)),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	s, err := eng.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr := runTurn(t, s,
		"Call the GetEngineSecret tool and reply with exactly the secret phrase it returns, nothing else.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	called := false
	for _, name := range tr.toolCalls {
		if name == "GetEngineSecret" {
			called = true
		}
	}
	if !called {
		t.Fatalf("model never called the host tool (calls: %v, reply: %q)", tr.toolCalls, tr.result.Text)
	}
	if !strings.Contains(tr.result.Text, secret) {
		t.Fatalf("final reply does not carry the host secret (reply: %q)", tr.result.Text)
	}
	t.Logf("host tool injection verified: model called GetEngineSecret and echoed %q", secret)
}
