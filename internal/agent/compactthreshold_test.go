package agent

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/woca/internal/compact"
	"github.com/projanvil/woca/internal/config"
	"github.com/projanvil/woca/internal/tools"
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

// /compact is not the threshold rule: far under it, the turns ahead of the
// latest are still summarized and the latest one stays.
func TestForceCompactSummarizesFarUnderTheThreshold(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "summary"), nil, true, 1_000_000)
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
	}
	out, err := a.ForceCompact(t.Context(), history)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || !compact.IsSummary(out[0]) || out[1].Content != "second question" || out[2].Content != "second answer" {
		t.Fatalf("manual compaction under the threshold = %+v", out)
	}
}

// A run that compacts at its start says so on its stream, ahead of
// everything the run itself emits; a run under the limit says nothing.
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

func TestWithoutASummarizerCompactionStaysOff(t *testing.T) {
	a := newCompactionAgent(t, namedFake("glm-4.6", "ok"), nil, false, 10)
	if a.summarizerModel() != nil {
		t.Fatal("no summarizer was configured")
	}
	if got := a.CompactHistory(t.Context(), bigHistory()); len(got) != 8 {
		t.Fatalf("history must stay untouched, got %d messages", len(got))
	}
}
