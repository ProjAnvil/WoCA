package agent

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// bigConversation is bigHistory as four complete exchanges: the manual
// compaction rule keys on the latest assistant reply.
func bigConversation() []messages.Message {
	out := make([]messages.Message, 0, 8)
	for i := range 4 {
		line := "this is a fairly long line of text to push the token estimate up "
		out = append(out, messages.Human(line+string(rune('a'+i))), messages.AI(line+string(rune('e'+i))))
	}
	return out
}

func namedFake(name, reply string) language.ChatModel {
	return namedModel{language.NewFakeChatModel(language.WithResponses(messages.AI(reply))), name}
}

// newCompactionAgent builds an agent for the compaction tests. With follows
// set the summarizer is the chat model and tracks its swaps; otherwise
// summarizer is pinned.
func newCompactionAgent(t *testing.T, model, summarizer language.ChatModel, follows bool, threshold int) *Agent {
	t.Helper()
	a, err := New(Config{
		Model:                  model,
		Registry:               tools.NewRegistry(t.TempDir()),
		SystemPrompt:           "test",
		PermissionMode:         config.ModeBypass,
		CompactThreshold:       threshold,
		Summarizer:             summarizer,
		SummarizerFollowsModel: follows,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Given an agent with SummarizerFollowsModel set and a 200k-window model,
// When the model is switched to a 128k-window model, an unknown-window
// model, and pinned/negative compactLimit values are set,
// Then the threshold follows the live model's window (160k → 102.4k → off),
// a pinned number is reported as configured, and other negatives disable.
func TestCompactThresholdFollowsTheLiveModelWindow(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "summary"), nil, true, AutoCompactThreshold)
	if got := a.CompactThreshold(); got != 160_000 { // 200k window
		t.Fatalf("threshold = %d, want 160000", got)
	}
	if err := a.SetModel(namedFake("deepseek-chat", "summary")); err != nil {
		t.Fatal(err)
	}
	if got := a.CompactThreshold(); got != 102_400 { // 128k window
		t.Fatalf("threshold after the switch = %d, want 102400", got)
	}
	if err := a.SetModel(namedFake("custom-gateway-model", "summary")); err != nil {
		t.Fatal(err)
	}
	if got := a.CompactThreshold(); got != 0 {
		t.Fatalf("an unknown window must leave auto-compaction off, got %d", got)
	}

	// A pinned number is reported as configured; other negatives disable.
	a.compactLimit = 12_000
	if got := a.CompactThreshold(); got != 12_000 {
		t.Fatalf("pinned threshold = %d", got)
	}
	a.compactLimit = -7
	if got := a.CompactThreshold(); got != 0 {
		t.Fatalf("negative threshold = %d, want 0", got)
	}
}

// Given a ~132k-token history over a 200k-window model and then a switch to
// a 128k-window model,
// When CompactHistory is checked on each,
// Then the history stays put under the 200k limit, and the first check on
// the smaller model summarizes — the compacted history opens with a summary
// and lands under the new limit.
func TestAutoCompactRunsFirstAfterSwitchToASmallerModel(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "summary"), nil, true, AutoCompactThreshold)
	// ~132k tokens: over the 128k model's derived limit, under the 200k
	// model's.
	history := make([]messages.Message, 0, 1300)
	for range 1300 {
		history = append(history, messages.Human(strings.Repeat("word ", 100)))
	}
	if got := a.CompactHistory(t.Context(), history); len(got) != len(history) {
		t.Fatalf("under the 200k model's limit the history must stay, got %d messages", len(got))
	}
	if err := a.SetModel(namedFake("deepseek-chat", "summary")); err != nil {
		t.Fatal(err)
	}
	got := a.CompactHistory(t.Context(), history)
	if len(got) >= len(history) || !compact.IsSummary(got[0]) {
		t.Fatalf("the first compaction check on the smaller model must summarize, got %d messages opening with %+v", len(got), got[0])
	}
	if tokens := compact.EstimateTokens(got); tokens > 102_400 {
		t.Fatalf("compacted history still over the limit: %d tokens", tokens)
	}
}

// Given an agent whose summarizer follows the chat model,
// When SetModel switches models,
// Then the summarizer rebinds to the new bare chat model — not the
// observed/bound form the conversation uses.
func TestSetModelRebindsTheFollowingSummarizer(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "summary"), nil, true, 10)
	next := namedFake("deepseek-chat", "summary")
	if err := a.SetModel(next); err != nil {
		t.Fatal(err)
	}
	// The bare model, not the observed/bound form the conversation uses.
	if got := a.summarizerModel(); got != next {
		t.Fatalf("summarizer = %#v after the switch, want the new chat model", got)
	}
}

// Given an agent with a pinned summarizer (not following the model),
// When SetModel switches models,
// Then the pinned summarizer survives the switch unchanged.
func TestSetModelKeepsAPinnedSummarizer(t *testing.T) {
	pinned := language.NewFakeChatModel(language.WithResponses(messages.AI("summary")))
	a := newCompactionAgent(t, namedFake("glm-4.6", "ok"), pinned, false, 10)
	if err := a.SetModel(namedFake("deepseek-chat", "ok")); err != nil {
		t.Fatal(err)
	}
	if got := a.summarizerModel(); got != pinned {
		t.Fatalf("a pinned summarizer must survive a model switch, got %#v", got)
	}
}

// Given an agent whose following summarizer failed enough times to trip the
// auto-compact breaker,
// When SetModel swaps in a working one,
// Then the breaker resets with the summarizer it counted for — the failures
// belonged to the previous model — and auto-compaction runs again.
func TestSetModelResetsTheAutoCompactBreaker(t *testing.T) {
	m := namedModel{failingSummarizer{language.NewFakeChatModel()}, "glm-4.6"}
	a := newCompactionAgent(t, m, nil, true, 10)
	history := bigHistory()
	for range maxCompactFails {
		a.CompactHistory(t.Context(), history)
	}
	if !a.autoCompactTripped() {
		t.Fatal("the breaker should be tripped")
	}
	// The failures belonged to the previous model's summarizer.
	if err := a.SetModel(namedFake("glm-4.6", "summary")); err != nil {
		t.Fatal(err)
	}
	if a.autoCompactTripped() {
		t.Fatal("the breaker must reset with the summarizer it counted for")
	}
	if got := a.CompactHistory(t.Context(), history); len(got) >= len(history) {
		t.Fatalf("auto-compaction must run again after the switch, got %d messages", len(got))
	}
}

// TestForceCompactSummarizesFarUnderTheThreshold: given a two-exchange
// history far under the configured threshold,
// When /compact (ForceCompact) runs,
// Then it is not the threshold rule: the turns ahead of the latest are
// still summarized and the latest exchange stays verbatim.
func TestForceCompactSummarizesFarUnderTheThreshold(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "summary"), nil, true, 1_000_000)
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
	}
	out, err := a.ForceCompact(t.Context(), history, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || !compact.IsSummary(out[0]) || out[1].Content != "second question" || out[2].Content != "second answer" {
		t.Fatalf("manual compaction under the threshold = %+v", out)
	}
}

// recordingSummarizer answers from the wrapped fake while recording every
// streaming call's input — the prompt SummarizeWithModel builds (the
// summarizer streams, so Stream is the tap).
type recordingSummarizer struct {
	*language.FakeChatModel
	mu     sync.Mutex
	inputs [][]messages.Message
}

func (r *recordingSummarizer) Stream(ctx context.Context, input []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	r.mu.Lock()
	r.inputs = append(r.inputs, input)
	r.mu.Unlock()
	return r.FakeChatModel.Stream(ctx, input, opts...)
}

// lastPrompt returns the most recent call's prompt text ("" when none).
func (r *recordingSummarizer) lastPrompt() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.inputs) == 0 || len(r.inputs[len(r.inputs)-1]) == 0 {
		return ""
	}
	return r.inputs[len(r.inputs)-1][0].Content
}

// Given a forced compaction carrying an instructions directive,
// When the summarizer prompt is captured,
// Then the directive rides it as one trailing line behind the unchanged
// base prompt, while the automatic compaction carries no directive.
func TestForceCompactThreadsInstructionsToTheSummarizer(t *testing.T) {
	summarizer := &recordingSummarizer{FakeChatModel: language.NewFakeChatModel(language.WithResponses(messages.AI("summary")))}
	a := newCompactionAgent(t, namedFake("glm-4.6", "reply"), summarizer, false, 1_000_000)
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
	}
	if _, err := a.ForceCompact(t.Context(), history, "keep the API decisions"); err != nil {
		t.Fatal(err)
	}
	prompt := summarizer.lastPrompt()
	if !strings.HasPrefix(prompt, "You are performing a context compaction") {
		t.Fatalf("the base summarization prompt must stay: %q", prompt)
	}
	if !strings.Contains(prompt, "\n\nFocus the summary on: keep the API decisions") {
		t.Fatalf("the summarizer prompt missed the instructions: %q", prompt)
	}

	// The automatic rule summarizes the same history without a directive.
	a2 := newCompactionAgent(t, namedFake("glm-4.6", "reply"), summarizer, false, 10)
	a2.CompactHistory(t.Context(), history)
	if prompt := summarizer.lastPrompt(); strings.Contains(prompt, "Focus the summary on:") {
		t.Fatalf("the automatic compaction must not carry instructions: %q", prompt)
	}
}

// TestStreamReportsRunStartCompaction: given an over-limit history and a
// short under-limit one,
// When each is streamed,
// Then the over-limit run leads its stream with exactly one CompactionNote
// (before > after, after within the limit) ahead of everything the run
// itself emits, and the under-limit run reports nothing.
func TestStreamReportsRunStartCompaction(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "reply"),
		language.NewFakeChatModel(language.WithResponses(messages.AI("summary"))), false, 300)
	big := make([]messages.Message, 0, 10)
	for range 10 {
		big = append(big, messages.Human(strings.Repeat("word ", 50)), messages.AI("an answer"))
	}
	var notes []CompactionNote
	led := false
	for chunk, err := range a.Stream(t.Context(), big, NewThreadID()) {
		if err != nil {
			t.Fatal(err)
		}
		note, ok := chunk.Payload.(CompactionNote)
		if !ok {
			if len(notes) == 0 && (chunk.Mode == lggraph.StreamCustom || chunk.Mode == lggraph.StreamUpdates) {
				led = true
			}
			continue
		}
		notes = append(notes, note)
	}
	if led || len(notes) != 1 || notes[0].Before <= notes[0].After || notes[0].After > 300 {
		t.Fatalf("compaction notes = %+v (run emitted first: %v), want one leading note that brought the history under the limit", notes, led)
	}

	for chunk, err := range a.Stream(t.Context(), big[:2], NewThreadID()) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := chunk.Payload.(CompactionNote); ok {
			t.Fatal("a run under the limit must not report a compaction")
		}
	}
}

// Given an agent configured with no summarizer,
// When CompactHistory is checked,
// Then summarizerModel stays nil and compaction stays off — the history is
// untouched.
func TestWithoutASummarizerCompactionStaysOff(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "ok"), nil, false, 10)
	if a.summarizerModel() != nil {
		t.Fatal("no summarizer was configured")
	}
	if got := a.CompactHistory(t.Context(), bigHistory()); len(got) != 8 {
		t.Fatalf("history must stay untouched, got %d messages", len(got))
	}
}
