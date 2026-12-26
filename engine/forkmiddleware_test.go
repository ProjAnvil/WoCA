package engine_test

// forkmiddleware_test.go verifies that the fork's prebuilt middleware
// mounts on the woca engine's middleware plane as-is — the embedder
// battery question: what a host can pull off the shelf today.

import (
	"context"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"

	"github.com/projanvil/woca/engine"
)

// drainShelf drains one Ask's event stream up to its result event.
func drainShelf(t *testing.T, evs <-chan engine.Event) engine.Result {
	t.Helper()
	var res engine.Result
	for ev := range evs {
		if ev.Type == engine.EventResult {
			res = *ev.Result
		}
	}
	return res
}

// newShelfEngine assembles an engine with the given middleware mounted, a
// scripted model, and the permissive posture the shelf tests need.
func newShelfEngine(t *testing.T, mws ...any) *engine.Engine {
	t.Helper()
	eng, err := engine.New(t.Context(),
		engine.WithModel("claude-sonnet-4-5"),
		engine.WithChatModel(language.NewFakeChatModel(
			language.WithResponses(messages.AI("shelf reply")),
		)),
		engine.WithWorkdir(t.TempDir()),
		engine.WithMiddleware(mws...),
		engine.WithPermissionMode("bypass"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

// shelfAsk runs one Ask against a fresh session.
func shelfAsk(t *testing.T, eng *engine.Engine) {
	t.Helper()
	s, err := eng.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	evs, err := s.Ask(t.Context(), "hello shelf")
	if err != nil {
		t.Fatal(err)
	}
	res := drainShelf(t, evs)
	if res.IsError {
		t.Fatalf("shelf ask errored: %s", res.ErrorText)
	}
}

// Given the fork prebuilt ModelCallLimit middleware mounted on the engine
// with a per-run limit,
// When one ask runs a single model call,
// Then the run completes — mounting works (the fork's thread-limit counter
// rides state that woca rebuilds per run, so on this plane the thread limit
// degrades to per-run; the boundary is documented in the README).
func TestForkModelCallLimitMounts(t *testing.T) {
	limit := 1
	mw, err := middleware.NewModelCallLimitMiddleware(nil, &limit, "error")
	if err != nil {
		t.Fatal(err)
	}
	shelfAsk(t, newShelfEngine(t, mw))
}

// Given one instance of every mountable fork prebuilt family,
// When each is constructed and mounted on an engine that then serves one
// ask,
// Then every construction compiles against the woca plane and the run
// completes — the interface contract holds across the shelf (behavior of
// each family is covered by the fork's own suite).
func TestForkPrebuiltsConstructAndMount(t *testing.T) {
	retry, err := middleware.NewModelRetryMiddleware()
	if err != nil {
		t.Fatal(err)
	}
	toolRetry, err := middleware.NewToolRetryMiddleware()
	if err != nil {
		t.Fatal(err)
	}
	summarizer := middleware.NewSummarizationMiddleware(func(ctx context.Context, prompt string, msgs []messages.Message) (string, error) {
		return "summarized", nil
	})
	fallback := middleware.NewModelFallbackMiddleware("claude-sonnet-4-5", "claude-haiku-4-5")
	pii, err := middleware.NewPIIMiddleware("email")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		mw   any
	}{
		{"model retry", retry},
		{"tool retry", toolRetry},
		{"summarization", summarizer},
		{"model fallback", fallback},
		{"pii scanner", pii},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shelfAsk(t, newShelfEngine(t, tc.mw))
		})
	}
}
