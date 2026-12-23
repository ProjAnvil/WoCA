package model

import (
	"context"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/ratelimiters"

	"github.com/projanvil/woca/engine/tracing"
)

type recordingSink struct {
	spans []tracing.Span
}

func (r *recordingSink) Record(_ context.Context, sp tracing.Span) {
	r.spans = append(r.spans, sp)
}

func installSink(t *testing.T) *recordingSink {
	t.Helper()
	rec := &recordingSink{}
	prev := tracing.Default()
	tracing.SetDefault(rec)
	t.Cleanup(func() { tracing.SetDefault(prev) })
	return rec
}

// Given a fake model wrapped by Observe and a run/session-scoped context,
// When Invoke succeeds, Then exactly one "chat" LLM span is recorded with
// OK status, input/output token attributes, and run/session tags.
func TestObserveInvokeRecordsChatSpan(t *testing.T) {
	rec := installSink(t)

	resp := messages.AI("hello")
	resp.UsageMetadata = messages.UsageMetadata{InputTokens: 12, OutputTokens: 34, TotalTokens: 46}
	inner := language.NewFakeChatModel(language.WithResponses(resp))
	m := Observe(inner)

	ctx := tracing.WithRun(t.Context(), "run-1", "sess-1")
	got, err := m.Invoke(ctx, []messages.Message{messages.Human("hi")})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if got.Content != "hello" {
		t.Fatalf("content = %q", got.Content)
	}

	if len(rec.spans) != 1 {
		t.Fatalf("recorded %d spans", len(rec.spans))
	}
	sp := rec.spans[0]
	if sp.Name != "chat" || sp.Kind != tracing.KindLLM || sp.Status != tracing.StatusOK {
		t.Fatalf("span = %+v", sp)
	}
	if sp.Attributes[string(tracing.AttrOperationName)] != "chat" {
		t.Fatalf("operation attr = %v", sp.Attributes)
	}
	if in, ok := sp.Attributes[string(tracing.AttrUsageInputTokens)].(int); !ok || in != 12 {
		t.Fatalf("input tokens = %v", sp.Attributes[string(tracing.AttrUsageInputTokens)])
	}
	if out, ok := sp.Attributes[string(tracing.AttrUsageOutputTokens)].(int); !ok || out != 34 {
		t.Fatalf("output tokens = %v", sp.Attributes[string(tracing.AttrUsageOutputTokens)])
	}
	// The run/session tags ride the ctx: downstream grouping keys on them.
	if sp.Tags["run_id"] != "run-1" || sp.Tags["session_id"] != "sess-1" {
		t.Fatalf("tags = %v", sp.Tags)
	}
}

// Given an ObservedModel whose inner invoke fails through a failing rate
// limiter, When Invoke errors, Then a single span with error status is
// recorded.
func TestObserveInvokeErrorStatus(t *testing.T) {
	rec := installSink(t)

	inner := language.NewFakeChatModel(language.WithRateLimiter(failingLimiter{}))
	m := Observe(inner)

	if _, err := m.Invoke(t.Context(), []messages.Message{messages.Human("hi")}); err == nil {
		t.Fatal("expected invoke error")
	}
	if len(rec.spans) != 1 {
		t.Fatalf("recorded %d spans", len(rec.spans))
	}
	if rec.spans[0].Status != tracing.StatusError {
		t.Fatalf("status = %v", rec.spans[0].Status)
	}
}

// Given an ObservedModel streaming two chunks whose final chunk carries
// usage metadata, When the stream is drained and closed, Then one "chat"
// span is recorded carrying the input/output token usage.
func TestObserveStreamEndsSpanWithUsage(t *testing.T) {
	rec := installSink(t)

	final := messages.AI("hel")
	final.UsageMetadata = messages.UsageMetadata{InputTokens: 5, OutputTokens: 7, TotalTokens: 12}
	inner := language.NewFakeChatModel(language.WithStreamChunks(
		messages.AI("h"), final,
	))
	m := Observe(inner)

	st, err := m.Stream(t.Context(), []messages.Message{messages.Human("hi")})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	for {
		_, ok, err := st.Next(t.Context())
		if err != nil {
			t.Fatalf("next: %v", err)
		}
		if !ok {
			break
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if len(rec.spans) != 1 {
		t.Fatalf("recorded %d spans", len(rec.spans))
	}
	sp := rec.spans[0]
	if sp.Name != "chat" {
		t.Fatalf("span = %+v", sp)
	}
	if in, ok := sp.Attributes[string(tracing.AttrUsageInputTokens)].(int); !ok || in != 5 {
		t.Fatalf("input tokens = %v", sp.Attributes[string(tracing.AttrUsageInputTokens)])
	}
	if out, ok := sp.Attributes[string(tracing.AttrUsageOutputTokens)].(int); !ok || out != 7 {
		t.Fatalf("output tokens = %v", sp.Attributes[string(tracing.AttrUsageOutputTokens)])
	}
}

// Given the capability side channels (Name keys the prompt cache, Unwrap
// lets token counting reach the inner model), When the ObservedModel is
// probed, Then Name() returns a non-empty string and Unwrap() forwards
// the inner model — the wrapper stays transparent.
func TestObservePassesNameAndUnwrapThrough(t *testing.T) {
	inner := language.NewFakeChatModel()
	m := Observe(inner)

	n, ok := m.(interface{ Name() string })
	if !ok || n.Name() == "" {
		t.Fatalf("Name() = %v, %v", n, ok)
	}
	u, ok := m.(interface{ Unwrap() language.ChatModel })
	if !ok || u.Unwrap() == nil {
		t.Fatal("Unwrap not forwarded")
	}
}

// Given an ObservedModel over a tool-calling inner model, When BindTools
// is called, Then the bound model is itself an *ObservedModel.
func TestObserveBindToolsRewraps(t *testing.T) {
	inner := language.NewFakeChatModel(language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}))
	m := Observe(inner)

	bound, err := m.BindTools(nil)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	if _, ok := bound.(*ObservedModel); !ok {
		t.Fatalf("bound model = %T", bound)
	}
}

// Given an already-observed model (restore paths re-set a previously
// installed model), When Observe wraps it again, Then it is returned as-is
// — re-wrapping would break identity comparisons and double-record spans.
func TestObserveIdempotent(t *testing.T) {
	m := Observe(language.NewFakeChatModel())
	if Observe(m) != m {
		t.Fatal("Observe must return an already-observed model as-is")
	}
}

type failingLimiter struct{}

func (failingLimiter) Acquire(context.Context, bool) (bool, error) {
	return false, context.DeadlineExceeded
}

var _ ratelimiters.RateLimiter = failingLimiter{}
