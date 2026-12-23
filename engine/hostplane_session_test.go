// Batch-4 behavior tests: the session plane (spec §5) — CancelTurn,
// thread identity, transcript round-trip, stateless turns,
// RunWithMessages, and the deferred-interrupt park/Resume cycle.
package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agent"
)

func echoModel(reply string) language.ChatModel {
	return language.NewFakeChatModel(language.WithResponses(messages.AI(reply)))
}

// TestCancelTurnKeepsSession: Given a turn blocked on a never-answering
// model, When CancelTurn fires, Then the in-flight turn stops without
// ending the session — the cancelled subtype flushes, cancellation
// propagates promptly, and the next Ask works.
func TestCancelTurnKeepsSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// A model that never answers until ctx dies: block on the run ctx.
	slow := blockingModel{FakeChatModel: language.NewFakeChatModel()}
	s, err := NewSession(ctx, WithChatModel(&slow), WithWorkdir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	evs, err := s.Ask(ctx, "take your time")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // let the turn reach the model
	cancelledAt := time.Now()
	s.CancelTurn()

	var res *Result
	for ev := range evs {
		if ev.Type == EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("cancelled turn must flush a result event")
	}
	if res.Subtype != "cancelled" {
		t.Fatalf("subtype = %q, want cancelled", res.Subtype)
	}
	if elapsed := time.Since(cancelledAt); elapsed > 3*time.Second {
		t.Fatalf("turn lingered %v after CancelTurn — cancellation did not propagate", elapsed)
	}
	// The session survives: a normal Ask goes through.
	evs, err = s.Ask(ctx, "again")
	if err != nil {
		t.Fatalf("session unusable after CancelTurn: %v", err)
	}
	for range evs {
	}
}

// blockingModel blocks in Invoke until ctx is done (a never-answering
// model for cancellation tests); everything else rides the fake.
type blockingModel struct {
	*language.FakeChatModel
}

func (m *blockingModel) Invoke(ctx context.Context, in []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	<-ctx.Done()
	return messages.AI(""), ctx.Err()
}
func (m *blockingModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (m *blockingModel) BindTools(bound []coretools.Tool) (language.ChatModel, error) { return m, nil }

// TestSessionIDStable: Given a session, When turns run, Then ID is
// non-empty and stable across the session — it pins the checkpoint
// thread.
func TestSessionIDStable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx, WithChatModel(echoModel("ok")), WithWorkdir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := s.ID()
	if id == "" {
		t.Fatal("ID must not be empty")
	}
	if s.ID() != id {
		t.Fatal("ID must be stable")
	}
	evs, _ := s.Ask(ctx, "hi")
	for range evs {
	}
	if s.ID() != id {
		t.Fatal("ID changed across turns")
	}
}

// TestTranscriptRoundTrip: Given turn one's conversation exported via
// Transcript and seeded into a fresh session with WithTranscript,
// When turn two asks, Then its model SEES the imported history.
func TestTranscriptRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	first := language.NewFakeChatModel(language.WithResponses(messages.AI("the codename is MINT-42")))
	s1, err := NewSession(ctx, WithChatModel(first), WithWorkdir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := s1.Ask(ctx, "tell me a codename")
	for range evs {
	}
	tr := s1.Transcript()
	if len(tr) == 0 {
		t.Fatal("transcript empty after a turn")
	}
	s1.Close()

	var seen []string
	recall := recordingModel{FakeChatModel: language.NewFakeChatModel(), replies: []string{"recalled"}, seen: &seen}
	s2, err := NewSession(ctx, WithChatModel(&recall), WithWorkdir(t.TempDir()), WithTranscript(tr))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	evs, _ = s2.Ask(ctx, "what was the codename?")
	for range evs {
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "MINT-42") {
		t.Fatalf("second session's model did not see the seeded transcript: %q", joined)
	}
}

// recordingModel records the prompts it receives and replays fixed
// replies; everything else rides the fake.
type recordingModel struct {
	*language.FakeChatModel
	replies []string
	seen    *[]string
	n       int
}

func (m *recordingModel) Invoke(ctx context.Context, in []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	var b strings.Builder
	for _, msg := range in {
		b.WriteString(msg.Content)
		b.WriteString("\n")
	}
	*m.seen = append(*m.seen, b.String())
	reply := "done"
	if m.n < len(m.replies) {
		reply = m.replies[m.n]
	}
	m.n++
	return messages.AI(reply), nil
}
func (m *recordingModel) Capabilities() language.ChatModelCapabilities {
	return language.ChatModelCapabilities{}
}
func (m *recordingModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	msg, err := m.Invoke(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	return runnables.NewSliceStream([]messages.Message{msg}), nil
}
func (m *recordingModel) BindTools(bound []coretools.Tool) (language.ChatModel, error) {
	return m, nil
}

// TestStatelessTurns: Given WithStatelessTurns and two prompts,
// When the second turn runs, Then it sees only its own prompt — turn
// one's prompt is gone.
func TestStatelessTurns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var seen []string
	rec := recordingModel{FakeChatModel: language.NewFakeChatModel(), replies: []string{"one", "two"}, seen: &seen}
	s, err := NewSession(ctx, WithChatModel(&rec), WithWorkdir(t.TempDir()), WithStatelessTurns())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []string{"FIRST-MARKER", "SECOND-MARKER"} {
		evs, _ := s.Ask(ctx, p)
		for range evs {
		}
	}
	if strings.Contains(seen[1], "FIRST-MARKER") {
		t.Fatalf("stateless turn two saw turn one's prompt: %q", seen[1])
	}
	if !strings.Contains(seen[1], "SECOND-MARKER") {
		t.Fatalf("turn two lost its own prompt: %q", seen[1])
	}
}

// TestRunWithMessages: Given a complete input slice (system, history,
// current question), When the session's next ask runs, Then the host's
// slice is the turn's input — the host's system message replaces the
// engine's system insertion — and a slice with no system message first
// errors.
func TestRunWithMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var seen []string
	rec := recordingModel{FakeChatModel: language.NewFakeChatModel(), replies: []string{"ok"}, seen: &seen}
	s, err := RunWithMessages(ctx, []InputMessage{
		messages.System("HOST-SYSTEM-MARKER answer briefly"),
		messages.Human("earlier question"),
		messages.AI("earlier answer"),
		messages.Human("current question"),
	}, WithChatModel(&rec), WithWorkdir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, _ := s.Ask(ctx, "and now?")
	for range evs {
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "HOST-SYSTEM-MARKER") {
		t.Fatalf("host system message did not reach the model: %q", joined)
	}
	if !strings.Contains(joined, "earlier answer") {
		t.Fatalf("seeded conversation lost: %q", joined)
	}

	// Validation: no system message first errors.
	if _, err := RunWithMessages(ctx, []InputMessage{messages.Human("no system")}); err == nil {
		t.Fatal("missing host system message must error")
	}
}

// TestDeferredInterruptParkAndResume covers the deferred cycle: Given a
// Write permission pause under WithDeferredInterrupts, When the run
// parks, Then EventInterrupt lands on the SAME stream with the card
// view, Resume("y") continues the run to completion (the Write executes),
// and the stream then closes with the terminal result; a Resume with
// nothing parked errors.
func TestDeferredInterruptParkAndResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, Content: "Writing.", ToolCalls: []messages.ToolCall{
				{ID: "c1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("written after approval"),
		))
	s, err := NewSession(ctx,
		WithChatModel(model), WithWorkdir(t.TempDir()),
		WithDeferredInterrupts(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	evs, err := s.Ask(ctx, "write the file")
	if err != nil {
		t.Fatal(err)
	}

	var parkedSeen, parked *Interrupt
	var res *Result
	var toolEvents []*ToolEvent
consume:
	for {
		select {
		case ev, ok := <-evs:
			if !ok {
				break consume
			}
			switch ev.Type {
			case EventInterrupt:
				parkedSeen = ev.Interrupt
				parked = ev.Interrupt
			case EventResult:
				res = ev.Result
			case EventToolStart, EventToolEnd:
				toolEvents = append(toolEvents, ev.Tool)
			}
			if parked != nil && res == nil {
				// The stream is parked: answer it once.
				cards := s.PendingInterrupts()
				if len(cards) == 0 {
					t.Fatal("PendingInterrupts empty while parked")
				}
				card := cards[0]
				if card.Kind == "" || card.NS == "" {
					t.Fatalf("card view incomplete: %+v", card)
				}
				if err := s.Resume(ctx, CardAnswer{Key: card.NS, Value: "y"}); err != nil {
					t.Fatalf("Resume: %v", err)
				}
				parked = nil // answered — the continuation events follow
			}
		case <-time.After(20 * time.Second):
			t.Fatal("parked stream never completed after Resume")
		}
	}
	if parkedSeen == nil {
		t.Fatal("deferred mode never parked (no EventInterrupt)")
	}
	if res == nil || res.IsError {
		t.Fatalf("turn did not complete after resume: %+v", res)
	}
	var wrote bool
	for _, te := range toolEvents {
		if te.Name == "Write" && te.Phase == agent.ToolPhaseEnd && !te.Denied {
			wrote = true
		}
	}
	if !wrote {
		t.Fatalf("Write never executed after approval: %+v", toolEvents)
	}
	// Resume with nothing parked errors.
	if err := s.Resume(ctx, CardAnswer{Key: "bogus", Value: "y"}); err == nil {
		t.Fatal("Resume without a park must error")
	}
}

// TestDeferredAndHandlerMutuallyExclusive: Given both WithDeferredInterrupts
// and WithInterruptHandler, When New builds, Then the mutual-exclusion
// error is returned.
func TestDeferredAndHandlerMutuallyExclusive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, err := New(t.Context(),
		WithChatModel(echoModel("x")),
		WithDeferredInterrupts(),
		WithInterruptHandler(func(ctx context.Context, i Interrupt) (any, error) { return "y", nil }),
	)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("want mutual-exclusion error, got %v", err)
	}
}
