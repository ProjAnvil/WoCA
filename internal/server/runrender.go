// runrender.go turns the graph's stream chunks into the run's live
// transcript: delta accumulation, provisional/committed message records,
// the partial transcript a cancelled run persists, and the elapsed-time
// accounting the running pill reads.

package server

import (
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	"github.com/projanvil/woca/engine/agent"
)

// render translates one stream chunk into SSE events: custom payloads carry
// token/reasoning deltas (and goal-cycle messages), update chunks carry the
// message batches nodes produced. The same chunks feed the partial-transcript
// accumulator (see the Run field comment) so a cancelled run can persist what
// already streamed.
func (r *Run) render(chunk lggraph.StreamChunk) {
	switch chunk.Mode {
	case lggraph.StreamCustom:
		switch v := chunk.Payload.(type) {
		case string:
			if v != "" {
				r.accumulateDelta(v)
				r.emit(Event{Type: EventDelta, Data: map[string]any{"text": v}})
			}
		case agent.ReasoningDelta:
			if v.Text != "" {
				r.emit(Event{Type: EventReasoning, Data: map[string]any{"text": v.Text}})
			}
		case agent.GoalNote:
			// Goal-loop narration (banners, per-cycle chatter) streams as its
			// own event type so the chat never mistakes it for the answer.
			if v.Text != "" {
				r.emit(Event{Type: EventGoalNote, Data: map[string]any{"text": v.Text}})
			}
		case agent.GoalFinalReply:
			// The goal run's single unified reply — the one goal text that
			// reaches the chat as an answer.
			if v.Text != "" {
				r.accumulateDelta(v.Text)
				r.emit(Event{Type: EventDelta, Data: map[string]any{"text": v.Text}})
			}
		case agent.GoalDelta:
			// Messages produced inside a goal execute cycle stream through
			// the custom channel; render them like normal-run messages.
			r.recordProvisional(v.Message)
			r.renderMessage(v.Message)
		case agent.CompactionNote:
			// The conversation was summarized ahead of a model request: a
			// notice for the chat, never a delta.
			r.emit(Event{Type: EventCompaction, Data: compactionPayload{Before: v.Before, After: v.After}})
		}
	case lggraph.StreamUpdates:
		updates, _ := chunk.Payload.(map[string]any)
		for _, nodeUpdate := range updates {
			state, _ := nodeUpdate.(map[string]any)
			msgs := agent.MessagesFrom(state)
			r.recordCommitted(msgs)
			for _, m := range msgs {
				r.renderMessage(m)
			}
		}
	}
}

// accumulateDelta appends streamed assistant text (string and GoalFinalReply
// custom chunks) to the pending buffer. The buffer is superseded — not
// completed — by the owning node's updates batch (recordCommitted): a
// cancel landing mid-stream keeps the partial text as a trailing AI message.
func (r *Run) accumulateDelta(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deltaBuf += text
}

// recordProvisional remembers one goal-cycle message seen via a GoalDelta
// custom chunk. The goal graph re-delivers every cycle message in the
// execute node's updates batch when the cycle commits (dual channel), so
// provisional copies live only in the uncommitted window. Messages carrying
// a graph-stamped id are deduped per id: an inner-graph resume replays the
// completed siblings' writes (with their original ids) as GoalDelta chunks
// again, and the uncommitted window must keep each copy once.
func (r *Run) recordProvisional(m messages.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m.ID != "" {
		if r.provisionalID == nil {
			r.provisionalID = map[string]bool{}
		}
		if r.provisionalID[m.ID] {
			return
		}
		r.provisionalID[m.ID] = true
	}
	r.provisional = append(r.provisional, m)
}

// recordCommitted folds one updates-batch message group into the partial
// transcript. The batch is the authoritative copy of the node's messages,
// so it discards any provisional goal-cycle copies it supersedes, and an
// AI-bearing batch flushes the streamed-text buffer (the complete message
// replaces its stream). Messages carrying a graph-stamped id are deduped
// per id: when a parked superstep resumes, the fork re-streams the
// completed siblings' writes with their ORIGINAL ids (graph.go:1446-1450)
// — writes already emitted live before the pause — and a second copy in
// the partial transcript would persist duplicate tool results a strict
// provider rejects on the next round's replay.
func (r *Run) recordCommitted(msgs []messages.Message) {
	if len(msgs) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range msgs {
		if m.ID != "" {
			if r.committedIDs == nil {
				r.committedIDs = map[string]bool{}
			}
			if r.committedIDs[m.ID] {
				continue
			}
			r.committedIDs[m.ID] = true
		}
		r.committed = append(r.committed, m)
	}
	r.provisional = nil
	r.provisionalID = nil
	for _, m := range msgs {
		if m.Role == messages.RoleAI {
			r.deltaBuf = ""
			break
		}
	}
}

// partialTranscript assembles the run's partial transcript for a cancel:
// the committed batches, the provisional goal-cycle messages whose batch
// never landed, and the still-buffered streamed text as a trailing AI
// message when the model node never committed. nil when nothing streamed
// (command runs).
func (r *Run) partialTranscript() []messages.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var partial []messages.Message
	partial = append(partial, r.committed...)
	partial = append(partial, r.provisional...)
	if r.deltaBuf != "" {
		partial = append(partial, messages.AI(r.deltaBuf))
	}
	return partial
}

// runElapsed reports time since startWith entry (post-promotion); 0 before
// the run started. Parked waits count (documented in the spec: the wording
// says how long the run lived, not how long it worked).
func (r *Run) runElapsed() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.startedAt.IsZero() {
		return 0
	}
	return time.Since(r.startedAt)
}

// renderMessage emits the SSE events for one transcript message.
func (r *Run) renderMessage(m messages.Message) {
	switch m.Role {
	case messages.RoleAI:
		for _, tc := range m.ToolCalls {
			r.emit(Event{Type: EventToolCall, Data: toolCallPayload{
				ID:   tc.ID,
				Name: tc.Name,
				Args: tc.Args,
			}})
		}
	case messages.RoleTool:
		r.emit(Event{Type: EventToolResult, Data: toolResultPayload{
			ToolCallID: m.ToolCallID,
			Content:    m.Content,
		}})
	}
}
