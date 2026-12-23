package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
)

// Given a session with a small transcript (the hover-driven context
// indicator's payload source) and a live Anthropic claude-sonnet-4-5 config,
// When GET /api/sessions/{id}/context is served,
// Then the payload reports the model, the provider table's 200k context
// window, the estimated categories from the transcript (system, memory,
// tools, history_human, history_ai) and a non-zero estimated total.
func TestSessionContextEndpoint(t *testing.T) {
	s := New(Config{
		Agent:   newTestAgent(t),
		Static:  fstest.MapFS{},
		Logger:  zerolog.Nop(),
		WorkDir: t.TempDir(),
		CfgLive: func() config.Config {
			return config.Config{Provider: config.ProviderAnthropic, Model: "claude-sonnet-4-5"}
		},
	})
	// A session with a small transcript (the workspace groups it in the index,
	// which is also where workspaceOf resolves the breakdown's workspace).
	sid := "ctx-test"
	if err := s.sessions.save(t.Context(), sid, []messages.Message{
		messages.Human("hello there"),
		messages.AI("hi!"),
	}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/sessions/" + sid + "/context")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var info agent.ContextInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.Model != "claude-sonnet-4-5" {
		t.Fatalf("model = %q", info.Model)
	}
	if info.ContextWindow != 200_000 {
		t.Fatalf("context window = %d, want 200000", info.ContextWindow)
	}
	keys := map[string]bool{}
	for _, c := range info.Categories {
		keys[c.Key] = true
	}
	for _, k := range []string{"system", "memory", "tools", "history_human", "history_ai"} {
		if !keys[k] {
			t.Fatalf("category %q missing: %+v", k, info.Categories)
		}
	}
	if info.EstimatedTotal == 0 {
		t.Fatalf("estimated total is zero")
	}
}

// Given a session with no transcript (hovering a freshly created,
// still-empty session must work),
// When GET /api/sessions/{id}/context is served,
// Then it answers 200 rather than erroring, with an estimated total that
// still counts the system prompt + tools.
func TestSessionContextUnknownSession(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/sessions/nope/context")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200", resp.StatusCode)
	}
	var info agent.ContextInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.EstimatedTotal == 0 {
		t.Fatalf("empty session should still count system prompt + tools")
	}
}
