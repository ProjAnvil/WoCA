// Cross-restart rehydration tests (spec §5.3): a fresh session pinned
// onto the paused thread (WithThreadID + the shared saver) reconstructs
// the pending cards from the checkpoint and ResumeFromCheckpoint
// continues the run. The two sessions model a process restart — the
// second knows only the thread id and the saver.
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
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
)

// writeCallModel is INPUT-DRIVEN and stateless: it answers from the
// conversation's shape — the pending tool call until the last message is
// that call's result, the final text afterwards — never from a script
// position. A script-positioned fake re-issues the same tool call on a
// fresh instance after a cross-restart resume: the paused run HAS
// consumed the call, and replaying it creates a same-shaped NEW pause
// that masquerades as a failed resume (the fork issue #3 artifact — the
// discriminator probe counted toolRuns=1 during the "failed" call).
type writeCallModel struct {
	*language.FakeChatModel
}

func (m *writeCallModel) Invoke(ctx context.Context, in []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	for _, msg := range in {
		if msg.Role == messages.RoleTool && msg.ToolCallID == "c1" {
			return messages.AI("written after the restart approval"), nil
		}
	}
	return messages.Message{Role: messages.RoleAI, Content: "Writing.", ToolCalls: []messages.ToolCall{
		{ID: "c1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
	}}, nil
}

func (m *writeCallModel) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	msg, err := m.Invoke(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	return runnables.NewSliceStream([]messages.Message{msg}), nil
}

func (m *writeCallModel) BindTools(bound []coretools.Tool) (language.ChatModel, error) { return m, nil }

func newWriteCallModel() *writeCallModel {
	return &writeCallModel{FakeChatModel: language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}))}
}

// TestRehydrateResumeFromCheckpoint is the RED-GREEN TARGET: Given a
// session that parks at a Write approval and dies unresumed, When a fresh
// session pinned onto the same thread (WithThreadID + the shared saver)
// rehydrates — the pause survives the process — Then it lists the pending
// card from the checkpoint and ResumeFromCheckpoint drives the
// continuation to a successful terminal result.
func TestRehydrateResumeFromCheckpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	saver := &lgcheckpoint.MemorySaver{}

	// The "first process": parks at the Write approval and dies unresumed.
	first, err := NewSession(ctx,
		WithChatModel(newWriteCallModel()), WithWorkdir(t.TempDir()),
		WithCheckpointSaver(saver), WithDeferredInterrupts(),
	)
	if err != nil {
		t.Fatal(err)
	}
	threadID := first.ID()
	evs, err := first.Ask(ctx, "write the file")
	if err != nil {
		t.Fatal(err)
	}
	var parkedAt bool
	for ev := range evs {
		if ev.Type == EventInterrupt {
			parkedAt = true
			// The parked stream stays open by design: model the process
			// death by cancelling the turn, then drain the remainder.
			first.CancelTurn()
		}
	}
	if !parkedAt {
		t.Fatal("first session never parked")
	}
	first.Close() // the process dies with the pause unresolved

	// The "restarted process": a fresh session pinned onto the thread.
	second, err := NewSession(ctx,
		WithChatModel(newWriteCallModel()), WithWorkdir(t.TempDir()),
		WithCheckpointSaver(saver), WithDeferredInterrupts(),
		WithThreadID(threadID),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	cards := second.PendingInterrupts()
	if len(cards) == 0 {
		t.Fatal("rehydrated session sees no pending interrupt from the checkpoint")
	}
	if cards[0].Kind == "" || cards[0].NS == "" {
		t.Fatalf("rehydrated card view incomplete: %+v", cards[0])
	}

	revs, err := second.ResumeFromCheckpoint(ctx, CardAnswer{Key: cards[0].NS, Value: "y"})
	if err != nil {
		t.Fatalf("ResumeFromCheckpoint: %v", err)
	}
	var res *Result
	for ev := range revs {
		switch ev.Type {
		case EventResult:
			res = ev.Result
		case EventAssistant:
			if ev.Message != nil && !strings.Contains(ev.Message.Content, "written after the restart approval") {
				// the continuation's final message
			}
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("continuation did not complete: %+v", res)
	}
	if !strings.Contains(res.Text, "written after the restart approval") {
		t.Fatalf("terminal result lost the continuation reply: %q", res.Text)
	}
}

// TestRehydrateNegativePaths covers the negative paths: Given a session
// with no paused checkpoint, When PendingInterrupts and
// ResumeFromCheckpoint run, Then the list is empty and the resume errors;
// Given a live park, When a concurrent checkpoint resume or a wrong-key
// Resume runs, Then the checkpoint resume is refused as "in progress"
// (the live pause belongs to Resume) and the wrong key errors.
func TestRehydrateNegativePaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	saver := &lgcheckpoint.MemorySaver{}

	plain, err := NewSession(ctx,
		WithChatModel(echoModel("ok")), WithWorkdir(t.TempDir()),
		WithCheckpointSaver(saver),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if cards := plain.PendingInterrupts(); len(cards) != 0 {
		t.Fatalf("no pause exists, got %+v", cards)
	}
	if _, err := plain.ResumeFromCheckpoint(ctx); err == nil {
		t.Fatal("ResumeFromCheckpoint without a pause must error")
	}

	parked, err := NewSession(ctx,
		WithChatModel(newWriteCallModel()), WithWorkdir(t.TempDir()),
		WithCheckpointSaver(saver), WithDeferredInterrupts(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer parked.Close()
	evs, _ := parked.Ask(ctx, "write")
	parkedSeen := false
	for ev := range evs {
		if ev.Type == EventInterrupt {
			parkedSeen = true
			// A parked turn owns the thread: the in-flight guard refuses a
			// concurrent checkpoint resume (the live pause belongs to
			// Resume).
			if _, err := parked.ResumeFromCheckpoint(ctx); err == nil || !strings.Contains(err.Error(), "in progress") {
				t.Fatalf("parked turn must refuse ResumeFromCheckpoint, got %v", err)
			}
			if err := parked.Resume(ctx, CardAnswer{Key: "bogus", Value: "y"}); err == nil {
				t.Fatal("wrong answer key must error")
			}
			parked.CancelTurn()
		}
	}
	if !parkedSeen {
		t.Fatal("setup: session never parked")
	}
}
