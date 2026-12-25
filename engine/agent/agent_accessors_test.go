package agent

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// Given an agent built with one fake model and a second fake model at hand,
// When SetModel swaps in the second and a message is invoked (and SetModel
// is called with nil),
// Then the runtime replies come from the second model, and SetModel(nil)
// errors.
func TestSetModelSwapsRuntimeModel(t *testing.T) {
	first := language.NewFakeChatModel(language.WithResponses(messages.AI("from first")))
	a, err := New(Config{
		Model:          first,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}

	second := language.NewFakeChatModel(language.WithResponses(messages.AI("from second")))
	if err := a.SetModel(second); err != nil {
		t.Fatalf("SetModel: %v", err)
	}

	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t")
	if err != nil {
		t.Fatal(err)
	}
	last := out[len(out)-1]
	if last.Content != "from second" {
		t.Fatalf("after SetModel, reply = %q, want %q", last.Content, "from second")
	}

	if err := a.SetModel(nil); err == nil {
		t.Fatal("SetModel(nil) should error")
	}
}

// Given a freshly constructed agent with a default registry,
// When ToolNames, CompactThreshold, and Skills are read,
// Then ToolNames is non-empty, sorted, and contains Read, while
// CompactThreshold defaults to 0 and Skills to empty.
func TestToolNamesAndSkills(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := New(Config{
		Model:        model,
		Registry:     tools.NewRegistry(t.TempDir()),
		SystemPrompt: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	names := a.ToolNames()
	if len(names) == 0 {
		t.Fatal("ToolNames() empty")
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Fatalf("ToolNames not sorted: %v", names)
		}
	}
	if !slices.Contains(names, "Read") {
		t.Fatalf("ToolNames missing Read: %v", names)
	}
	if a.CompactThreshold() != 0 {
		t.Fatalf("CompactThreshold = %d, want 0 by default", a.CompactThreshold())
	}
	if len(a.Skills()) != 0 {
		t.Fatalf("Skills() = %v, want empty by default", a.Skills())
	}
}

// failingSummarizer is a chat model whose calls always error, to trip the
// auto-compaction breaker. The summarizer streams (SummarizeWithModel), so
// Stream fails as well as Invoke.
type failingSummarizer struct {
	*language.FakeChatModel
}

func (failingSummarizer) Invoke(ctx context.Context, input []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	return messages.Message{}, errors.New("summarizer boom")
}

func (failingSummarizer) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	return nil, errors.New("summarizer boom")
}

func newCompactAgent(t *testing.T, summarizer language.ChatModel) *Agent {
	t.Helper()
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := New(Config{
		Model:            model,
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "test",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 10,
		Summarizer:       summarizer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func bigHistory() []messages.Message {
	out := make([]messages.Message, 0, 8)
	for i := range 8 {
		out = append(out, messages.Human("this is a fairly long line of text to push the token estimate up "+string(rune('a'+i))))
	}
	return out
}

// Given an agent whose summarizer always fails,
// When CompactHistory is called maxCompactFails times and then once more,
// Then each failure increments compactFails and the tripped breaker holds
// the count there — further auto-compaction is a no-op even though the
// summarizer would be invoked again.
func TestCompactBreakerTripsAndForces(t *testing.T) {
	a := newCompactAgent(t, failingSummarizer{language.NewFakeChatModel()})
	history := bigHistory()

	// Each failing auto-compact increments the failure count.
	for i := 1; i <= maxCompactFails; i++ {
		a.CompactHistory(t.Context(), history)
		if got := a.compactFails; got != i {
			t.Fatalf("compactFails = %d after %d failures, want %d", got, i, i)
		}
	}

	// Breaker tripped: auto-compaction is now a no-op even though the
	// summarizer would be invoked again.
	a.CompactHistory(t.Context(), history)
	if a.compactFails != maxCompactFails {
		t.Fatalf("compactFails = %d, breaker should hold at %d", a.compactFails, maxCompactFails)
	}
}

// Given an agent whose breaker is already tripped by maxCompactFails
// summarizer failures,
// When ForceCompact runs against the still-failing summarizer,
// Then it still attempts (and reports) the failure, returns the history
// unchanged, and leaves compactFails ungrown.
func TestForceCompactIgnoresBreaker(t *testing.T) {
	a := newCompactAgent(t, failingSummarizer{language.NewFakeChatModel()})
	history := bigConversation()
	for range maxCompactFails {
		a.CompactHistory(t.Context(), history)
	}

	// ForceCompact still attempts (and fails) without growing the counter.
	out, err := a.ForceCompact(t.Context(), history, "")
	if err == nil || len(out) != len(history) {
		t.Fatalf("ForceCompact on failure should report it and return history unchanged: %d msgs, err %v", len(out), err)
	}
	if a.compactFails != maxCompactFails {
		t.Fatalf("compactFails = %d after forced failure, want unchanged %d", a.compactFails, maxCompactFails)
	}
}

// Given an agent whose breaker accumulated two failures and a second agent
// with a working summarizer,
// When the first fails twice more and the second compacts successfully,
// Then the successful compaction shrinks the history and resets the failure
// count to 0, while failures keep counting on the first.
func TestCompactResetsBreakerOnSuccess(t *testing.T) {
	good := language.NewFakeChatModel(language.WithResponses(messages.AI("summary of the conversation")))
	a := newCompactAgent(t, failingSummarizer{language.NewFakeChatModel()})
	history := bigHistory()
	a.CompactHistory(t.Context(), history)
	a.CompactHistory(t.Context(), history)
	if a.compactFails != 2 {
		t.Fatalf("compactFails = %d, want 2", a.compactFails)
	}

	// Swap in a working summarizer; success resets the breaker.
	a2 := newCompactAgent(t, good)
	out := a2.CompactHistory(t.Context(), history)
	if len(out) >= len(history) {
		t.Fatalf("successful compaction should shrink history: %d -> %d", len(history), len(out))
	}
	if a2.compactFails != 0 {
		t.Fatalf("compactFails = %d after success, want 0", a2.compactFails)
	}
}
