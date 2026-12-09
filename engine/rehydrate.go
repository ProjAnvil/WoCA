// Cross-restart deferred-interrupt rehydration (spec 2026-12-09 §5.3):
// the checkpoint seam. The pause state already lives in the durable
// saver (the graph-native HITL design checkpoints pause cards); a fresh
// session pinned onto the same thread (WithThreadID + WithCheckpointSaver)
// reconstructs the pending cards and continues the run with
// ResumeFromCheckpoint. Nothing here touches the fork — Agent.Resume is
// the cross-process resume and Graph().GetState is the read surface.

package engine

import (
	"context"
	"errors"
	"fmt"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/engine/agent"
)

// checkpointCards reads the thread's latest paused checkpoint and returns
// its cards (nil when the thread has no pause, no saver, or on a read
// failure — the latter surfaced for the explicit resume entry).
func (s *Session) checkpointCards(ctx context.Context) ([]agent.PauseCard, error) {
	if s.opts.Storage.Saver == nil {
		return nil, nil
	}
	snap, err := s.ap.Agent.Graph().GetState(ctx, lgcheckpoint.Config{ThreadID: s.sessionID})
	if err != nil {
		return nil, fmt.Errorf("engine: checkpoint state for thread %q: %w", s.sessionID, err)
	}
	return agent.PauseCards(snap.Interrupts), nil
}

// PendingInterrupts returns the pending pause's cards: the live park of
// an in-flight deferred turn first; otherwise, with a durable saver
// configured, the thread's latest paused checkpoint (the cross-restart
// view — a fresh session pinned onto the thread sees the pause the prior
// process left behind).
func (s *Session) PendingInterrupts() []Interrupt {
	s.mu.Lock()
	park := s.park
	busy := s.busy
	s.mu.Unlock()
	if park != nil {
		if len(park.cards) == 1 {
			return []Interrupt{park.view}
		}
		return park.view.Interrupts
	}
	if busy {
		return nil
	}
	cards, err := s.checkpointCards(context.Background())
	if err != nil || len(cards) == 0 {
		return nil
	}
	return rehydratedViews(cards)
}

// rehydratedViews builds the public views of checkpoint-reconstructed
// cards (the single/multi shapes mirror interruptFromCards).
func rehydratedViews(cards []agent.PauseCard) []Interrupt {
	if len(cards) == 1 {
		i := interruptFrom(cards[0].Value)
		i.NS = agent.CardKey(cards[0])
		return []Interrupt{i}
	}
	agg := Interrupt{Kind: "multi"}
	for _, c := range cards {
		i := interruptFrom(c.Value)
		i.NS = agent.CardKey(c)
		agg.Interrupts = append(agg.Interrupts, i)
	}
	return agg.Interrupts
}

// ResumeFromCheckpoint continues a paused run after a process restart:
// the session must be pinned onto the paused thread (WithThreadID) with
// the same durable saver, and the answers address the checkpointed cards
// (PendingInterrupts carries their keys). The returned channel streams
// the continuation — tool execution, assistant messages, and the terminal
// result — exactly like an Ask stream; under the deferred posture a
// re-pause parks again and later Resume/ResumeFromCheckpoint calls answer
// it. A live in-process park belongs to Resume instead.
func (s *Session) ResumeFromCheckpoint(ctx context.Context, answers ...CardAnswer) (<-chan Event, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if s.busy {
		s.mu.Unlock()
		return nil, ErrAskInProgress
	}
	if s.park != nil {
		s.mu.Unlock()
		return nil, errors.New("engine: a live pause is parked — answer it with Resume")
	}
	s.busy = true
	s.mu.Unlock()

	cards, err := s.checkpointCards(ctx)
	if err != nil {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
		return nil, err
	}
	if len(cards) == 0 {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
		return nil, fmt.Errorf("engine: thread %q has no paused checkpoint to resume (durable saver required)", s.sessionID)
	}
	valid := map[string]bool{}
	for _, c := range cards {
		valid[agent.CardKey(c)] = true
	}
	for _, a := range answers {
		if !valid[a.Key] {
			s.mu.Lock()
			s.busy = false
			s.mu.Unlock()
			return nil, fmt.Errorf("engine: resume answer key %q addresses no pending card", a.Key)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	events := make(chan Event, 64)
	done := make(chan struct{})
	s.mu.Lock()
	s.turnCancel, s.turnDone, s.turnEvents = cancel, done, events
	s.mu.Unlock()
	go s.resumeTurn(runCtx, cancel, done, events, resumeValueFromAnswers(cards, answers))
	return events, nil
}

// resumeTurn delegates to the turn machinery with the resume slot set:
// the runner continues the thread's paused run (RunResumed), and every
// event lane — render, tool lifecycle, deltas, deferred re-parks — is the
// Ask stream's.
//
// Cold-instance warm-up (fork langchain-golang cold-resume re-raise): the
// FIRST resume against a pause checkpointed by another graph instance
// re-raises the pause once — the interrupted node re-executes only up to
// its interrupt site (the resume queue is empty, so the call panics at the
// pause point; nothing downstream runs) — and the second resume binds. A
// session that has not run a turn yet is cold by construction; warm the
// checkpoint ahead of the turn machinery, expecting the re-raise.
func (s *Session) resumeTurn(ctx context.Context, cancel context.CancelFunc, done chan struct{}, events chan Event, resumeValue any) {
	s.mu.Lock()
	cold := s.turnCount == 0
	s.mu.Unlock()
	if cold {
		_, _ = s.ap.Agent.Resume(ctx, s.sessionID, resumeValue)
	}
	s.turn(ctx, cancel, done, events, "", turnConfig{resumeValue: &resumeValue})
}
