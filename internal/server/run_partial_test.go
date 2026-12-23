package server

// run_partial_test.go pins the Run's partial-transcript accumulator (spec
// 2026-11-19-cancel-partial-output §D1): streamed text buffers until the
// owning node's updates batch lands the complete message; goal-cycle
// messages seen via GoalDelta custom chunks are provisional copies that the
// batch supersedes (the C1 dual-channel dedup — the goal graph emits every
// cycle message twice, and the partial transcript must keep each exactly
// once).

import (
	"context"
	"testing"
	"time"

	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
)

func customChunk(v any) lggraph.StreamChunk {
	return lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: v}
}

func updatesChunk(msgs ...messages.Message) lggraph.StreamChunk {
	return lggraph.StreamChunk{Mode: lggraph.StreamUpdates, Payload: map[string]any{
		"node": map[string]any{"messages": msgs},
	}}
}

func newPartialRun() *Run {
	ctx, cancel := context.WithCancel(context.Background())
	return newRun("r-partial", nil, ctx, cancel)
}

// sameMessage compares the fields the accumulator preserves (messages carry
// uncomparable slices, so equality is field-wise).
func sameMessage(a, b messages.Message) bool {
	return a.Role == b.Role && a.Content == b.Content && a.ToolCallID == b.ToolCallID &&
		len(a.ToolCalls) == len(b.ToolCalls)
}

func partialMatches(got []messages.Message, want ...messages.Message) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if !sameMessage(got[i], want[i]) {
			return false
		}
	}
	return true
}

// Given streamed text custom chunks followed by the node's updates batch
// (spec §D1 partial accumulator),
// When the partial transcript is sampled mid-stream and after the batch,
// Then the text buffers into one trailing AI message, and the committed
// batch (with its tool call) supersedes the buffer, landing the complete
// message exactly once.
func TestRunAccumulatorTextAndBatchSupersede(t *testing.T) {
	r := newPartialRun()
	r.render(customChunk("Hel"))
	r.render(customChunk("lo"))
	partial := r.partialTranscript()
	if len(partial) != 1 || partial[0].Role != messages.RoleAI || partial[0].Content != "Hello" {
		t.Fatalf("mid-stream partial = %v, want one AI('Hello')", partial)
	}
	ai := messages.AI("Hello")
	ai.ToolCalls = []messages.ToolCall{{ID: "c1", Name: "Read"}}
	r.render(updatesChunk(ai))
	partial = r.partialTranscript()
	if len(partial) != 1 || partial[0].Content != "Hello" || len(partial[0].ToolCalls) != 1 {
		t.Fatalf("post-batch partial = %v, want the committed AI message once", partial)
	}
}

// Given the goal graph's dual-channel delivery (C1 pin): execute-cycle
// messages arriving as GoalDelta custom chunks mid-cycle and again in the
// outer updates batch on commit,
// When the partial transcript is sampled in both windows,
// Then each message is kept exactly once (the batch supersedes the
// provisional copies) while the SSE face legitimately double-emits 2/2
// tool_call/tool_result events — the dedup lives in the accumulator, not
// the event stream.
func TestRunAccumulatorGoalDualChannelDedup(t *testing.T) {
	r := newPartialRun()
	ai := messages.AI("")
	ai.ToolCalls = []messages.ToolCall{{ID: "g1", Name: "Read"}}
	toolRes := messages.Tool("g1", "file body")

	// Mid-cycle window: messages streamed via GoalDelta only.
	r.render(customChunk(agent.GoalDelta{Message: ai}))
	r.render(customChunk(agent.GoalDelta{Message: toolRes}))
	partial := r.partialTranscript()
	if !partialMatches(partial, ai, toolRes) {
		t.Fatalf("mid-cycle partial = %v, want the two provisional messages once each", partial)
	}

	// The cycle commits: the outer batch re-delivers the same messages.
	r.render(updatesChunk(ai, toolRes))
	partial = r.partialTranscript()
	if !partialMatches(partial, ai, toolRes) {
		t.Fatalf("post-commit partial = %v, want each message exactly once (batch supersedes provisional)", partial)
	}
	// The SSE face DID double-emit — the dedup lives in the accumulator,
	// not in the event stream (reattach replay sees both passes).
	toolCalls, toolResults := 0, 0
	for _, ev := range r.history {
		switch ev.Type {
		case EventToolCall:
			toolCalls++
		case EventToolResult:
			toolResults++
		}
	}
	if toolCalls != 2 || toolResults != 2 {
		t.Fatalf("SSE counts = %d tool_call / %d tool_result, want 2/2 (dual channel)", toolCalls, toolResults)
	}
}

// Given a first goal cycle committed and a second cycle streaming its
// GoalDelta,
// When the partial transcript is sampled,
// Then the second cycle keeps its own provisional copy behind the committed
// first — the supersede rule is per-batch, not global.
func TestRunAccumulatorNextCycleProvisional(t *testing.T) {
	r := newPartialRun()
	ai1 := messages.AI("cycle one")
	r.render(customChunk(agent.GoalDelta{Message: ai1}))
	r.render(updatesChunk(ai1)) // cycle one commits

	ai2 := messages.AI("cycle two, uncommitted")
	r.render(customChunk(agent.GoalDelta{Message: ai2}))
	partial := r.partialTranscript()
	if len(partial) != 2 || partial[0].Content != "cycle one" || partial[1].Content != "cycle two, uncommitted" {
		t.Fatalf("partial = %v, want committed cycle one + provisional cycle two", partial)
	}
}

// Given a GoalFinalReply custom chunk,
// When the partial transcript is sampled,
// Then its text buffered like any streamed text.
func TestRunAccumulatorGoalFinalReplyBuffers(t *testing.T) {
	r := newPartialRun()
	r.render(customChunk(agent.GoalFinalReply{Text: "the answer"}))
	partial := r.partialTranscript()
	if len(partial) != 1 || partial[0].Content != "the answer" {
		t.Fatalf("partial = %v, want AI('the answer')", partial)
	}
}

// Given a run whose render face never fires (a command run),
// When the partial transcript is sampled,
// Then it accumulates nothing.
func TestRunPartialEmptyWithoutRender(t *testing.T) {
	r := newPartialRun()
	if got := r.partialTranscript(); got != nil {
		t.Fatalf("partial = %v, want nil (nothing rendered)", got)
	}
}

// Given a parked superstep resuming whose fork re-streams completed
// siblings' writes with their original message ids (final review finding 1;
// without idempotence a cancelled park-resume run persists duplicate tool
// results strict providers reject),
// When the replayed batch lands alongside fresh messages and a GoalDelta is
// re-delivered,
// Then the accumulator is idempotent per id: replayed messages append
// nothing, only the fresh ones are kept, and a re-delivered provisional
// keeps its single copy.
func TestRunAccumulatorResumeReplayDedup(t *testing.T) {
	r := newPartialRun()
	tool1 := messages.Tool("c1", "result one")
	tool1.ID = "msg-1"
	ai2 := messages.AI("")
	ai2.ID = "msg-2"
	ai2.ToolCalls = []messages.ToolCall{{ID: "c2", Name: "Read"}}

	r.render(updatesChunk(tool1))
	// The resume replays the sibling write (same id) alongside a fresh one.
	r.render(updatesChunk(tool1, ai2))

	partial := r.partialTranscript()
	if !partialMatches(partial, tool1, ai2) {
		t.Fatalf("partial = %v, want each id-recorded message exactly once (replay deduped)", partial)
	}

	// A re-delivered GoalDelta (the goal twin of the same resume replay)
	// also keeps its single provisional copy.
	delta := messages.AI("cycle reply")
	delta.ID = "msg-3"
	r.render(customChunk(agent.GoalDelta{Message: delta}))
	r.render(customChunk(agent.GoalDelta{Message: delta}))
	partial = r.partialTranscript()
	if !partialMatches(partial, tool1, ai2, delta) {
		t.Fatalf("partial = %v, want the provisional message once (replay deduped)", partial)
	}
}

// Given messages without ids (the dedup keys on ids only; the auto id is
// cleared since v0.15.0 stamps one),
// When the same batch is rendered twice,
// Then the historical append behavior holds and both copies land verbatim.
func TestRunAccumulatorWithoutIDsStillAppends(t *testing.T) {
	r := newPartialRun()
	m := messages.Tool("c1", "result")
	m.ID = ""
	r.render(updatesChunk(m))
	r.render(updatesChunk(m))
	partial := r.partialTranscript()
	if len(partial) != 2 {
		t.Fatalf("partial = %v, want id-less messages appended verbatim", partial)
	}
}

// Given a fresh run (elapsed 0 before any start),
// When startWith drives the post-promotion start stamp,
// Then runElapsed reads a small non-negative duration.
func TestRunStartedAtStampedByStartWith(t *testing.T) {
	r := newPartialRun()
	if r.runElapsed() != 0 {
		t.Fatal("elapsed before startWith must be 0")
	}
	done := make(chan []messages.Message, 1)
	r.startWith(func() ([]messages.Message, error) { return nil, nil }, func(m []messages.Message) { done <- m })
	<-done
	if r.runElapsed() < 0 || r.runElapsed() > 5*time.Second {
		t.Fatalf("runElapsed = %v, want a small non-negative duration", r.runElapsed())
	}
}
