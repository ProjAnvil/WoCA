package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine"
)

// TestQueryWithChatModel pins the host-model seam: Given WithChatModel
// with a scripted fake, When Query runs a turn, Then the host model is
// supplied verbatim and answers — no provider configuration needed.
func TestQueryWithChatModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	fake := language.NewFakeChatModel(language.WithResponses(messages.AI("from the host model")))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := engine.Query(ctx, "say hi",
		engine.WithWorkdir(t.TempDir()),
		engine.WithChatModel(fake),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var res *engine.Result
	for ev := range s.Events() {
		if ev.Type == engine.EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	if res.IsError {
		t.Fatalf("run errored: %s", res.ErrorText)
	}
	if res.Text != "from the host model" {
		t.Fatalf("result text = %q, want the host model's reply", res.Text)
	}
}

// TestWithChatModelAcceptsUnknownProvider pins issue #1 item 7: Given a
// host-injected ChatModel under an unknown provider ("ollama"), When
// Query builds, Then validation passes — the provider string is
// informational (prompt labels, the fallback build) — while BuildModel,
// its only consumer on the engine-build path, keeps rejecting it.
func TestWithChatModelAcceptsUnknownProvider(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	fake := language.NewFakeChatModel(language.WithResponses(messages.AI("from the host model")))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := engine.Query(ctx, "say hi",
		engine.WithWorkdir(t.TempDir()),
		engine.WithProvider("ollama"),
		engine.WithModel("llama3.1"),
		engine.WithChatModel(fake),
	)
	if err != nil {
		t.Fatalf("WithChatModel must bypass the provider whitelist: %v", err)
	}
	defer s.Close()

	res := collectResult(t, s)
	if res.IsError {
		t.Fatalf("run errored: %s", res.ErrorText)
	}
	if res.Text != "from the host model" {
		t.Fatalf("result text = %q, want the host model's reply", res.Text)
	}
}

func collectResult(t *testing.T, s *engine.Session) *engine.Result {
	t.Helper()
	var res *engine.Result
	for ev := range s.Events() {
		if ev.Type == engine.EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	return res
}
