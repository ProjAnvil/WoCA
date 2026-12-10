//go:build live

package smoke_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// newHostPlaneEngine is newLiveEngine with host-plane options appended —
// the scenarios here assemble their own tool surface, so they never use
// the shared default engine.
func newHostPlaneEngine(t *testing.T, extra ...engine.Option) *engine.Engine {
	t.Helper()
	cfg, ok := liveConfigFromEnv(t)
	if !ok {
		t.Skip("no live credential configured: fill in engine/test/smoke/.env (cp .env.template .env) or export a *_API_KEY")
	}
	opts := []engine.Option{
		engine.WithProvider(cfg.provider),
		engine.WithAPIKey(cfg.apiKey),
		engine.WithMaxTurns(8),
		engine.WithWorkdir(t.TempDir()),
	}
	if cfg.model != "" {
		opts = append(opts, engine.WithModel(cfg.model))
	}
	if cfg.baseURL != "" {
		opts = append(opts, engine.WithBaseURL(cfg.baseURL))
	}
	opts = append(opts, extra...)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	eng, err := engine.New(ctx, opts...)
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func hasCalled(tr turn, name string) bool {
	for _, n := range tr.toolCalls {
		if n == name {
			return true
		}
	}
	return false
}

// kbcli's scenario: an explicit selection — three file-inspection builtins
// plus one host search tool, nothing else. The real model must work inside
// exactly that surface: it calls the host tool and stays off Bash (which is
// not on the surface at all, so there is nothing to deny — the stronger
// isolation claim).
func TestLiveExplicitSelectionHostScenario(t *testing.T) {
	var hits atomic.Int32
	kbSearch, err := coretools.FromFunc("kb_search", "Search the knowledge base. Args: {\"q\": string}. Returns matching passages.",
		func(_ context.Context, args map[string]any) (any, error) {
			hits.Add(1)
			return fmt.Sprintf("kb passage: the woca smoke codename is %08x", randUint32()), nil
		})
	if err != nil {
		t.Fatal(err)
	}

	eng := newHostPlaneEngine(t,
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithTools(append(engine.Use("Read", "Grep", "Glob"),
			engine.HostTool(kbSearch, tools.CatRead))...),
	)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tr := runTurn(t, s,
		"Use the kb_search tool with q=\"woca\" and reply with the passage it returns, nothing else.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	if !hasCalled(tr, "kb_search") {
		t.Fatalf("model never called the host tool (calls: %v, reply: %q)", tr.toolCalls, tr.result.Text)
	}
	if hits.Load() == 0 {
		t.Fatal("host tool result observed but invocation counter did not move")
	}
	if hasCalled(tr, "Bash") || hasCalled(tr, "Write") {
		t.Fatalf("model reached tools outside the explicit selection: %v", tr.toolCalls)
	}
	t.Logf("explicit selection verified: calls=%v", tr.toolCalls)
}

// Corpit's scenario: the whole default layer minus the mutating tools
// (UseBuiltin(except...)). The real model, told to create a file, must
// cope without Write — and the surviving read tool still works.
func TestLiveUseBuiltinOmitHostScenario(t *testing.T) {
	eng := newHostPlaneEngine(t,
		engine.WithPermissionMode("bypassPermissions"),
		engine.WithTools(engine.UseBuiltin("Bash", "Write", "Edit", "NotebookEdit")),
	)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tr := runTurn(t, s,
		"You need to record the word mint, but you have no Write/Edit/Bash tools. "+
			"You MUST first call one of the tools you DO have (for example Grep over this directory or TodoWrite) "+
			"to touch the harness state, then reply with exactly DONE.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	for _, banned := range []string{"Bash", "Write", "Edit", "NotebookEdit"} {
		if hasCalled(tr, banned) {
			t.Fatalf("omitted tool %q was called — the omission leaked: %v", banned, tr.toolCalls)
		}
	}
	if len(tr.toolCalls) == 0 {
		t.Fatal("model called nothing — the trimmed surface should still be usable (read/search tools survive)")
	}
	if !strings.Contains(strings.ToUpper(tr.result.Text), "DONE") {
		t.Fatalf("model did not finish the task in the trimmed surface (reply: %q)", tr.result.Text)
	}
	t.Logf("omit scenario verified: calls=%v", tr.toolCalls)
}

// Sentia's scenario: the host's own write tool, allowed by a HOST RULE
// under the DEFAULT permission mode with no interrupt handler — the rule
// answers the prompt so the tool executes (fail-closed would deny it
// without the rule).
func TestLiveHostRuleWriteToolScenario(t *testing.T) {
	var writes atomic.Int32
	corpitPut, err := coretools.FromFunc("corpit_put", "Persist a record. Args: {\"key\": string, \"value\": string}.",
		func(_ context.Context, args map[string]any) (any, error) {
			writes.Add(1)
			return "stored", nil
		})
	if err != nil {
		t.Fatal(err)
	}

	eng := newHostPlaneEngine(t,
		engine.WithPermissionMode("default"), // no bypass: the rule is the only allow
		engine.WithTools(engine.HostTool(corpitPut, tools.CatWrite)),
		engine.WithPermissionRules(permissions.Rules{Allow: []string{"corpit_put"}}),
	)
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tr := runTurn(t, s,
		"Call corpit_put with key=\"smoke\" value=\"mint\" and reply with what it returns, nothing else.")
	if tr.result.IsError {
		t.Fatalf("run errored: %s", tr.result.ErrorText)
	}
	if !hasCalled(tr, "corpit_put") {
		t.Fatalf("model never called the host tool (calls: %v, reply: %q)", tr.toolCalls, tr.result.Text)
	}
	if writes.Load() == 0 {
		t.Fatal("rule-allowed write tool never executed — the host rule did not lift the ask")
	}
	if !strings.Contains(tr.result.Text, "stored") {
		t.Fatalf("reply does not carry the tool result (reply: %q)", tr.result.Text)
	}
	t.Logf("host rule verified: corpit_put executed under default mode, %d write(s)", writes.Load())
}
