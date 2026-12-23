package worker

// A dispatched run that auto-compacted persists the compaction summary with
// the transcript: without it the summarized messages would be lost with
// nothing standing in for them.

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/runstate"
)

// A dispatched run that auto-compacted persists the compaction summary
// with the transcript: without it the summarized messages would be lost
// with nothing standing in for them. Given a session over the
// compaction threshold, When the dispatched run completes, Then the
// saved transcript opens with the summary message, never contains a
// non-summary system prompt, is shorter than the original history, and
// ends with the run's AI reply.
func TestWorkerSavesCompactionSummary(t *testing.T) {
	summarizer := language.NewFakeChatModel(language.WithResponses(messages.AI("earlier work summarized")))
	a, err := agent.New(agent.Config{
		Model:            language.NewFakeChatModel(language.WithResponses(messages.AI("dispatch reply"))),
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "test",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 200,
		Summarizer:       summarizer,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Ten turns of ~50 estimated tokens: well over the 200-token threshold.
	history := make([]messages.Message, 0, 10)
	for range 10 {
		history = append(history, messages.Human(strings.Repeat("word ", 50)))
	}
	sessions := &memSessions{
		loaded: map[string][]messages.Message{"s1": history},
		saved:  map[string][]messages.Message{},
	}
	states := &memStates{}
	w, ledger := newDispatchFixtureWithAgent(t, sessions, states, a)
	snap, err := runstate.EncodeSnapshot(runstate.RunSnapshot{
		Prompt: "next question", SessionID: "s1", Workspace: t.TempDir(), ThreadID: "th-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Enqueue(t.Context(), runstate.Run{
		RunID: "r1", SessionID: "s1", ThreadID: "th-1", ConfigSnapshot: snap,
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Step(t.Context()); err != nil {
		t.Fatal(err)
	}

	saved := sessions.saved["s1"]
	if len(saved) == 0 || !compact.IsSummary(saved[0]) || !strings.Contains(saved[0].Content, "earlier work summarized") {
		t.Fatalf("the saved transcript must open with the compaction summary: %+v", saved)
	}
	for _, m := range saved {
		if m.Role == messages.RoleSystem && !compact.IsSummary(m) {
			t.Fatalf("the assembled system prompt must not be saved: %+v", m)
		}
	}
	if len(saved) >= len(history) {
		t.Fatalf("the summarized messages must be gone, got %d messages", len(saved))
	}
	if last := saved[len(saved)-1]; last.Role != messages.RoleAI || last.Content != "dispatch reply" {
		t.Fatalf("last saved = %+v", last)
	}
}
