// Batch-5 behavior tests: the governance plane (spec §6) — run limits,
// structured MCP specs, config-root isolation, Go gates, and Complete.
package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"

	"github.com/projanvil/woca/engine/agentbuild"
)

// The wall-clock limit fires between rounds: an already-expired budget
// aborts before the first model call with the typed subtype.
func TestWallClockLimitSubtype(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithChatModel(echoModel("ok")), WithWorkdir(t.TempDir()),
		WithWallClockTimeout(time.Nanosecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var res *Result
	for ev := range askOK(t, s, ctx, "hi") {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || !res.IsError || res.Subtype != "wallclock_exceeded" {
		t.Fatalf("want error wallclock_exceeded, got %+v", res)
	}
}

// The idle timeout fires the same way — the hung-run detector.
func TestIdleTimeoutSubtype(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithChatModel(echoModel("ok")), WithWorkdir(t.TempDir()),
		WithIdleTimeout(time.Nanosecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var res *Result
	for ev := range askOK(t, s, ctx, "hi") {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil || !res.IsError || res.Subtype != "idle_timeout" {
		t.Fatalf("want error idle_timeout, got %+v", res)
	}
}

func askOK(t *testing.T, s *Session, ctx context.Context, prompt string) <-chan Event {
	t.Helper()
	evs, err := s.Ask(ctx, prompt)
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	return evs
}

// Structured MCP specs validate ahead of connecting: unknown transports are
// rejected, stdio needs a command, http and sse need a URL.
func TestMCPServerSpecValidation(t *testing.T) {
	cases := []struct {
		spec agentbuild.MCPServerSpec
		want string
	}{
		{agentbuild.MCPServerSpec{}, "empty name"},
		{agentbuild.MCPServerSpec{Name: "x", Transport: agentbuild.MCPStdio}, "Command"},
		{agentbuild.MCPServerSpec{Name: "x", Transport: agentbuild.MCPHTTP}, "URL"},
		{agentbuild.MCPServerSpec{Name: "x", Transport: agentbuild.MCPSSE}, "URL"},
		{agentbuild.MCPServerSpec{Name: "x", Transport: "carrier-pigeon"}, "unknown transport"},
	}
	for _, tc := range cases {
		if err := tc.spec.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Validate(%+v) = %v, want containing %q", tc.spec, err, tc.want)
		}
	}
	if err := (agentbuild.MCPServerSpec{Name: "ok", Transport: agentbuild.MCPStdio, Command: "run"}).Validate(); err != nil {
		t.Errorf("valid stdio spec rejected: %v", err)
	}
	if err := (agentbuild.MCPServerSpec{Name: "ok", Transport: agentbuild.MCPHTTP, URL: "https://mcp.internal"}).Validate(); err != nil {
		t.Errorf("valid http spec rejected: %v", err)
	}
	if err := (agentbuild.MCPServerSpec{Name: "ok", Transport: agentbuild.MCPSSE, URL: "https://mcp.internal/sse"}).Validate(); err != nil {
		t.Errorf("valid sse spec rejected: %v", err)
	}
}

// ConfigRoot and NoHostImports flow through the bridge.
func TestConfigRootBridge(t *testing.T) {
	o := Options{Model: DefaultAnthropic, ConfigRoot: "/srv/woca-root"}
	bo, err := o.buildOptions("go")
	if err != nil {
		t.Fatal(err)
	}
	if bo.ConfigRoot != "/srv/woca-root" || bo.NoHostImports {
		t.Fatalf("ConfigRoot lost: %+v", bo)
	}
	o = Options{Model: DefaultAnthropic, NoHostImports: true}
	bo, _ = o.buildOptions("go")
	if !bo.NoHostImports || bo.ConfigRoot != "" {
		t.Fatalf("NoHostImports lost: %+v", bo)
	}
}

// A Go stop gate blocks the first stop and feeds the reason back to the
// model; the retry completes.
type onceGate struct {
	Plugin
	calls  int
	reason string
}

func (g *onceGate) ValidateStop(ctx context.Context) string {
	g.calls++
	if g.calls == 1 {
		return g.reason
	}
	return ""
}

func TestStopGateBlocksThenPasses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var seen []string
	rec := recordingModel{FakeChatModel: language.NewFakeChatModel(), replies: []string{"first", "second"}, seen: &seen}
	gate := &onceGate{reason: "GATE-REASON: artifacts missing"}
	s, err := NewSession(ctx, WithChatModel(&rec), WithWorkdir(t.TempDir()), WithPlugins(gate))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for ev := range askOK(t, s, ctx, "do the work") {
		if ev.Type == EventResult && ev.Result.IsError {
			t.Fatalf("turn errored: %+v", ev.Result)
		}
	}
	if gate.calls < 1 {
		t.Fatal("stop gate never ran")
	}
	if !strings.Contains(strings.Join(seen, "\n"), "GATE-REASON") {
		t.Fatalf("gate reason never reached the model: %q", seen)
	}
}

// Complete: one model invocation, system+user verbatim — no graph.
func TestComplete(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	out, err := Complete(context.Background(), "You are terse.", "say READY",
		WithChatModel(echoModel("READY")))
	if err != nil {
		t.Fatal(err)
	}
	if out != "READY" {
		t.Fatalf("Complete = %q", out)
	}
	if _, err := Complete(context.Background(), "s", "u"); err == nil {
		t.Fatal("Complete without a model must error")
	}
}

// Complete over the provider path: the built model answers a bare
// non-streaming request (the same construction the assembly uses).
func TestCompleteProviderPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"PROVIDER-REPLY"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`)
	}))
	defer srv.Close()
	out, err := Complete(context.Background(), "terse", "say the word",
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"),
		WithAPIKey("k"), WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if out != "PROVIDER-REPLY" {
		t.Fatalf("Complete(provider) = %q", out)
	}
}
