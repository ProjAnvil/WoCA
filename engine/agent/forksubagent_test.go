package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// spyModel records every model input and delegates to an inner model — used
// to assert what a forked subagent actually received. BindTools returns a
// bound spy sharing the same recording.
type spyModel struct {
	inner language.ChatModel
	rec   *spyRecorder
}

type spyRecorder struct {
	mu    sync.Mutex
	input []messages.Message
}

func newSpy(inner language.ChatModel) *spyModel {
	return &spyModel{inner: inner, rec: &spyRecorder{}}
}

func (s *spyModel) record(in []messages.Message) {
	s.rec.mu.Lock()
	s.rec.input = append([]messages.Message(nil), in...)
	s.rec.mu.Unlock()
}

func (s *spyModel) snapshot() []messages.Message {
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	return s.rec.input
}

func (s *spyModel) Invoke(ctx context.Context, in []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	s.record(in)
	return s.inner.Invoke(ctx, in, opts...)
}

func (s *spyModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	s.record(in)
	return s.inner.Stream(ctx, in, opts...)
}

func (s *spyModel) Batch(ctx context.Context, in [][]messages.Message, opts ...runnables.Option) ([]messages.Message, error) {
	return s.inner.Batch(ctx, in, opts...)
}

func (s *spyModel) BindTools(bound []coretools.Tool) (language.ChatModel, error) {
	b, err := s.inner.BindTools(bound)
	if err != nil {
		return nil, err
	}
	return &spyModel{inner: b, rec: s.rec}, nil
}

func (s *spyModel) Capabilities() language.ChatModelCapabilities { return s.inner.Capabilities() }

func (s *spyModel) InputSchema() schema.Schema  { return s.inner.InputSchema() }
func (s *spyModel) OutputSchema() schema.Schema { return s.inner.OutputSchema() }

// Given a fork:true Task call over a parent conversation with earlier turns
// and its own system prompt,
// When the forked subagent runs (spied) and the parent continues,
// Then the child sees the parent's conversation plus the <task-fork>
// directive — not just the bare prompt — opens with the PARENT's system
// message (deepagents 0.7.35 borrow: shared prefix for prompt-cache reuse),
// and the parent receives the forked report as the tool result.
func TestTaskForkInheritsConversation(t *testing.T) {
	parentModel := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "f1", Name: "Task", Args: map[string]any{
					"description": "continue in parallel",
					"prompt":      "finish the analysis",
					"fork":        true,
				}},
			}},
			messages.AI("parent done"),
		),
	)
	subSpy := newSpy(language.NewFakeChatModel(language.WithResponses(messages.AI("forked report"))))

	a, err := New(Config{
		Model:          parentModel,
		SubagentModel:  subSpy,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "parent-system",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}

	prior := []messages.Message{
		messages.Human("earlier question about the parser"),
		messages.AI("earlier answer: use recursion"),
	}
	out, err := a.Invoke(t.Context(), append(prior, messages.Human("please continue this in a fork")), "t")
	if err != nil {
		t.Fatal(err)
	}

	// The subagent saw the parent's conversation plus the fork directive —
	// not just the bare prompt.
	got := subSpy.snapshot()
	if len(got) == 0 {
		t.Fatal("subagent was never invoked")
	}
	var sawEarlier, sawFork, sawParentSystem bool
	for _, m := range got {
		if strings.Contains(m.Content, "earlier answer: use recursion") {
			sawEarlier = true
		}
		if strings.Contains(m.Content, "<task-fork>") && strings.Contains(m.Content, "finish the analysis") {
			sawFork = true
		}
		if strings.Contains(m.Content, "parent-system") {
			sawParentSystem = true
		}
	}
	if !sawEarlier || !sawFork {
		t.Fatalf("fork history missing pieces: earlier=%v fork=%v (%d messages)", sawEarlier, sawFork, len(got))
	}
	// deepagents 0.7.35 borrow: the fork carries the PARENT's system message
	// as the leading system — a shared prefix lets the provider reuse the
	// parent's prompt cache across both conversations.
	if !sawParentSystem || got[0].Role != messages.RoleSystem || !strings.Contains(got[0].Content, "parent-system") {
		t.Fatalf("forked child must open with the parent's system message, got %+v", got[:min(2, len(got))])
	}

	// The parent got the forked subagent's report back as the tool result.
	var report bool
	for _, m := range out {
		if m.Role == messages.RoleTool && strings.Contains(m.Content, "forked report") {
			report = true
		}
	}
	if !report {
		t.Fatalf("forked report missing from transcript: %+v", out)
	}
}

// Given a non-fork Task call over a parent conversation with earlier turns,
// When the subagent runs (spied),
// Then it starts from a blank slate — no inherited conversation, just the
// subagent system prompt plus the task prompt.
func TestTaskWithoutForkBlankSlate(t *testing.T) {
	parentModel := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "n1", Name: "Task", Args: map[string]any{"description": "fresh task", "prompt": "do it fresh"}},
			}},
			messages.AI("done"),
		),
	)
	subSpy := newSpy(language.NewFakeChatModel(language.WithResponses(messages.AI("fresh report"))))
	a, err := New(Config{
		Model:          parentModel,
		SubagentModel:  subSpy,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	prior := []messages.Message{
		messages.Human("earlier question about the parser"),
		messages.AI("earlier answer: use recursion"),
	}
	if _, err := a.Invoke(t.Context(), append(prior, messages.Human("spawn a helper")), "t"); err != nil {
		t.Fatal(err)
	}
	got := subSpy.snapshot()
	for _, m := range got {
		if strings.Contains(m.Content, "earlier answer") {
			t.Fatal("non-fork Task must not inherit the conversation")
		}
	}
	if len(got) != 2 { // subagent system prompt + the task prompt
		t.Fatalf("subagent input = %d messages, want 2: %+v", len(got), got)
	}
}

// TestForkKeepsTheCompactionSummary: given a compacted parent conversation
// whose summary rides as a System message,
// When a fork builds its initial state,
// Then it keeps the summary and takes the parent's system prompt for its own
// — the summary is the only record of the turns it stands for; it used to
// be stripped with the prompt.
func TestForkKeepsTheCompactionSummary(t *testing.T) {
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		SubagentModel:  language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "PARENT SYSTEM MARKER",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	summary := messages.System("<summary of earlier conversation>\nthe parser work: recursion chosen")
	a.setTranscript([]messages.Message{messages.System("PARENT SYSTEM MARKER"), summary, messages.Human("ctx")})
	state := a.sendArgs(t.Context(), a, messages.ToolCall{ID: "t0", Name: "Task", Args: map[string]any{"description": "d", "fork": true}})
	msgs := MessagesFrom(state)
	if len(msgs) != 4 || msgs[0].Content != "PARENT SYSTEM MARKER" || msgs[1].Content != summary.Content ||
		msgs[2].Content != "ctx" || !strings.Contains(msgs[3].Content, "<task-fork>") {
		t.Fatalf("fork state = %s, want the parent's prompt, the summary, the turns, the task", describeFork(msgs))
	}
}

// TestForkCompactsTheInheritedTurns: given a parent that grew past its
// compaction limit within the run,
// When a fork builds its initial state,
// Then the inherited turns get the parent's check — summarized under the
// parent's limit, keeping the prompt, the summary, the last turn, and the
// task.
func TestForkCompactsTheInheritedTurns(t *testing.T) {
	a, err := New(Config{
		Model:            language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		SubagentModel:    language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:         tools.NewRegistry(t.TempDir()),
		SystemPrompt:     "PARENT SYSTEM MARKER",
		PermissionMode:   config.ModeBypass,
		CompactThreshold: 100,
		Summarizer:       language.NewFakeChatModel(language.WithResponses(messages.AI("SUMMARY-TEXT"))),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.setTranscript([]messages.Message{
		messages.System("PARENT SYSTEM MARKER"),
		messages.Human(strings.Repeat("word ", 200)), messages.AI(strings.Repeat("word ", 200)),
		messages.Human("ctx"),
	})
	state := a.sendArgs(t.Context(), a, messages.ToolCall{ID: "t0", Name: "Task", Args: map[string]any{"description": "d", "fork": true}})
	msgs := MessagesFrom(state)
	if len(msgs) != 4 || msgs[0].Content != "PARENT SYSTEM MARKER" || !compact.IsSummary(msgs[1]) ||
		!strings.Contains(msgs[1].Content, "SUMMARY-TEXT") || msgs[2].Content != "ctx" {
		t.Fatalf("fork state = %s, want the parent's prompt, the summary, the last turn, the task", describeFork(msgs))
	}
}

// TestBackgroundForkKeepsTheCompactionSummary: given a background fork Task
// call and a parent history whose compaction summary leads it,
// When the background path builds the child's history on its own,
// Then the fork inherits the summary too — the child's input carries it as a
// system message.
func TestBackgroundForkKeepsTheCompactionSummary(t *testing.T) {
	subSpy := newSpy(language.NewFakeChatModel(language.WithResponses(messages.AI("forked report"))))
	a, err := New(Config{
		Model: &transcriptModel{script: []messages.Message{
			{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "t1", Name: "Task", Args: map[string]any{
					"description": "continue in parallel", "prompt": "finish the analysis",
					"run_in_background": true, "fork": true,
				}},
			}},
			messages.AI("parent done"),
		}},
		SubagentModel:  subSpy,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	prior := []messages.Message{
		messages.System("<summary of earlier conversation>\nthe parser work: recursion chosen"),
		messages.Human("later question"), messages.AI("later answer"),
	}
	pumpStream(t, a.Stream(t.Context(), append(prior, messages.Human("please continue this in a fork")), "thread-bg-fork-summary"))
	waitFor(t, 10*time.Second, func() bool {
		for _, m := range subSpy.snapshot() {
			if m.Role == messages.RoleSystem && strings.Contains(m.Content, "recursion chosen") {
				return true
			}
		}
		return false
	}, "background fork seeing the compaction summary")
}

// TestSubagentInheritsCompaction: given a compaction-configured parent
// agent,
// When a default subagent is built from it,
// Then the child compacts like its parent — the same threshold derived from
// the same model's window, and the parent's summarizer.
func TestSubagentInheritsCompaction(t *testing.T) {
	m := namedFake("glm-4.6", "ok")
	a := newCompactionAgent(t, m, nil, true, AutoCompactThreshold)
	sub, err := a.newSubagent(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if sub.CompactThreshold() != a.CompactThreshold() || sub.CompactThreshold() != 160_000 {
		t.Fatalf("child threshold = %d, parent %d, want both derived from the model's window", sub.CompactThreshold(), a.CompactThreshold())
	}
	if sub.summarizerModel() != a.summarizerModel() {
		t.Fatal("the child must summarize with the parent's summarizer")
	}
}

// describeFork renders a fork's initial state for failure messages.
func describeFork(msgs []messages.Message) string {
	var b strings.Builder
	for i, m := range msgs {
		if i > 0 {
			b.WriteString(" | ")
		}
		text := string([]rune(m.Content)[:min(60, len([]rune(m.Content)))])
		fmt.Fprintf(&b, "%s:%q", m.Role, text)
	}
	return b.String()
}
