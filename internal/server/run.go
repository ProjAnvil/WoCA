// run.go is the server's in-flight agent run: SSE fanout with sequence
// numbers, interrupt cards parked on graph pauses, cancellation with
// partial-transcript capture, and optional run_events mirroring.

package server

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/engine/tracing"
	"github.com/projanvil/woca/internal/platform/eventbus"
)

// Event is one SSE frame. Seq is a per-run monotonic sequence (from 1)
// assigned by emit; it is written as the SSE id: line for Last-Event-ID
// resume and never serialized into Data. It aliases the platform eventbus
// event type so server events flow over the shared Bus interface.
type Event = eventbus.Event

// subscriber receives live events for a single SSE connection.
type subscriber struct {
	ch chan Event
}

// parkedCard is one pending interrupt card of a parked pause: its answer
// key (NS, or ID for legacy NS-less interrupts), its wire kind
// (permission/ask/plan/approvals), its rendered payload, and — for
// approvals cards — the envelope's asks so the answer path can translate
// legacy {approve} bodies into per-ask ApprovalAnswers.
type parkedCard struct {
	id      string
	ns      string
	kind    string
	payload any
	asks    []agent.Ask
}

// key is the answer-map key addressing this card.
func (c parkedCard) key() string {
	if c.ns != "" {
		return c.ns
	}
	return c.id
}

// interruptState holds a parked graph pause awaiting an HTTP answer: every
// pending card of the pause (one per interrupt — the main approval
// envelope and/or each paused child), answered together.
type interruptState struct {
	cards []parkedCard
	reply chan any
}

// Run is one in-flight agent execution.
type Run struct {
	id     string
	a      *agent.Agent
	ctx    context.Context
	cancel context.CancelFunc
	// thread is the checkpoint thread id the runner will pin (minted by the
	// server so the externalized run ledger records the same value).
	thread string

	mu      sync.Mutex
	subs    map[*subscriber]struct{}
	history []Event
	pending *interruptState
	// Partial-transcript accumulator for cancelled runs (spec
	// 2026-11-19-cancel-partial-output §D1). render writes on the run
	// goroutine; the cancel path reads after runFn returned. committed
	// carries complete updates-batch messages; provisional carries
	// goal-cycle messages seen via GoalDelta custom chunks that their
	// owning node's batch has not yet superseded; deltaBuf accumulates
	// streamed assistant text until an AI-bearing batch lands the complete
	// message.
	committed     []messages.Message
	provisional   []messages.Message
	committedIDs  map[string]bool
	provisionalID map[string]bool
	deltaBuf      string
	// startedAt stamps startWith entry (post-promotion — queue wait
	// excluded, parked waits included): the origin of the aborted-after-Xs
	// elapsed copy.
	startedAt time.Time
	// lastCards holds the most recent park's cards by answer key — the
	// pause the run is currently leaving (or parked on). The buffering path
	// reads it to stamp each buffered entry with its approval's identity
	// (see cardIdentity), so the entry still addresses that approval when
	// the re-park mints a fresh interrupt NS.
	lastCards map[string]parkedCard
	// buffered holds answers that arrived while no pause was pending —
	// the resume window between a partial answer and the interrupted
	// sibling's re-park (the child must re-execute its approval node
	// first). They apply to the next park whose cards they address — by
	// key, or by approval identity when the re-park regenerated the NS —
	// and entries for approvals that never re-park are dropped with that
	// park (never orphaned while live, never immortal once gone).
	buffered []cardAnswerEntry
	done     bool // terminal event (done or error) emitted
	// finishKind records the terminal event type for the run ledger.
	finishKind string
	// finishCancelled, under mu, records whether the terminal done event was
	// a cancellation. The wake driver skips cancelled (and errored) runs
	// when deciding whether to re-check the session's queue — see ranClean.
	finishCancelled bool
	// stopReason, under mu, is the stamped stop cause (see the StopReason*
	// set): written EXACTLY ONCE at the single write point (cancelRun) —
	// the first cancel wins the label and later ones cannot relabel (a
	// parked-TTL timer firing after a user stop keeps user_stop). Empty
	// while the run has not stopped; readers fall back to user_stop for
	// cancellations that predate the typed causes.
	stopReason string
	// mirror, when set, persists every emitted event to the run ledger's
	// run_events stream (cross-instance SSE replay). Failures are the
	// caller's to log; they never block the live stream.
	mirror  func(ev Event)
	seq     int64        // under mu; last assigned Seq
	dropped atomic.Int64 // fanout drops on full subscriber channels
	// onFinish, when set, fires exactly once when the terminal event is
	// emitted — on error and cancellation too, before onDone runs.
	onFinish func()
	// sandboxClose destroys the run's local VM sandbox (nil when the run
	// executes without one). finish runs it exactly once with the terminal
	// event — the sandbox must outlive the run's last tool call but never
	// the run.
	sandboxClose func()
	// onPark / onResume notify the owner of interrupt transitions so the
	// session run state can flip to awaiting and back. Nil on runs that
	// never record state (command runs, bare tests).
	onPark   func()
	onResume func()
	// parkedTTL bounds how long this run may sit parked on an unanswered
	// interrupt before it is cancelled (runanswer.go waitParked). A per-run
	// value, snapshotted at construction: tests override it on their own
	// instance, so no two runs (or a test and a live run) share a mutable
	// global — that sharing was a data race under the parallel test load.
	parkedTTL time.Duration
}

// defaultParkedTTL is the production bound: how long a run may sit parked
// on an unanswered interrupt before it is cancelled (local decision — no
// industry precedent; see spec §6.3).
const defaultParkedTTL = 2 * time.Hour

func newRun(id string, a *agent.Agent, ctx context.Context, cancel context.CancelFunc) *Run {
	return &Run{
		id:        id,
		a:         a,
		ctx:       ctx,
		cancel:    cancel,
		subs:      map[*subscriber]struct{}{},
		parkedTTL: defaultParkedTTL,
	}
}

// ID returns the run identifier.
func (r *Run) ID() string { return r.id }

// Session returns the session id this run is scoped to — the run scope its
// ctx carries (set by newRunContext before the run exists, so it is stable
// for the Run's lifetime); "" for a run without one. The steer endpoint
// uses it to scope queued input to the session the user is looking at.
func (r *Run) Session() string {
	if sc, ok := tracing.RunFrom(r.ctx); ok {
		return sc.SessionID
	}
	return ""
}

// start runs the agent loop in a goroutine. onDone fires exactly once on
// every exit path; final is nil when the run ended with an error or cancel
// (nothing to persist), which lets callers hook post-run cleanup (session
// gate release) to a single point.
func (r *Run) start(history []messages.Message, onDone func([]messages.Message)) {
	r.startWith(func() ([]messages.Message, error) {
		return runner.New(r.a, r.handleInterrupt, r.render).WithThreadID(r.thread).Run(r.ctx, history)
	}, onDone)
}

// startGoal launches the goal loop (assess → execute → evaluate cycles) as a
// run, streaming its progress through the same SSE event vocabulary plus
// "goal" events pushed by the server on every goal-state change. onDone
// fires exactly once on every exit path; final is nil on error or cancel.
func (r *Run) startGoal(history []messages.Message, onDone func([]messages.Message)) {
	r.startWith(func() ([]messages.Message, error) {
		return runner.New(r.a, r.handleInterrupt, r.render).WithThreadID(r.thread).RunGoal(r.ctx, history)
	}, onDone)
}

// startWith runs runFn in a goroutine and routes its result through the
// shared finish/onDone path used by both start and startGoal.
func (r *Run) startWith(runFn func() ([]messages.Message, error), onDone func([]messages.Message)) {
	r.mu.Lock()
	r.startedAt = time.Now()
	r.mu.Unlock()
	go func() {
		final, err := runFn()
		if err != nil {
			if r.ctx.Err() != nil {
				reason := r.stopCause()
				// Spec 2026-11-19-cancel-partial-output §D4: every dangling
				// call of the partial transcript gets its synthesized
				// terminal result on the event stream BEFORE the done frame —
				// live tabs, reattach replay and the ledger mirror all see
				// the open tool cards close. Runs without a render face
				// (command runs) accumulate nothing, so they emit nothing.
				for _, m := range synthesizeAborted(r.partialTranscript(), reason, r.runElapsed()) {
					r.emit(Event{Type: EventToolResult, Data: toolResultPayload{
						ToolCallID: m.ToolCallID,
						Content:    m.Content,
					}})
				}
				// The done payload carries the stop cause next to
				// cancelled:true (the live UI distinguishes stop reasons
				// without waiting for the reload's persisted tag).
				r.finish(EventDone, map[string]any{"cancelled": true, "reason": reason})
			} else {
				r.finish(EventError, map[string]any{"message": err.Error()})
			}
			if onDone != nil {
				onDone(nil)
			}
			return
		}
		r.finish(EventDone, map[string]any{"cancelled": false})
		if onDone != nil {
			onDone(final)
		}
	}()
}

// finish emits the terminal event (done or error) and marks the run finished
// so the server can prune it from its registry once it ages out.
func (r *Run) finish(evType string, data map[string]any) {
	r.mu.Lock()
	first := !r.done
	r.done = true
	r.finishKind = evType
	if evType == EventDone {
		r.finishCancelled, _ = data["cancelled"].(bool)
	}
	hook := r.onFinish
	if first {
		// The run's sandbox teardown chains in front of the finish hook:
		// first-event only, so an abandoned or queue-rejected run also
		// destroys its container.
		if sbx := r.sandboxClose; sbx != nil {
			r.sandboxClose = nil
			fin := hook
			hook = func() {
				sbx()
				if fin != nil {
					fin()
				}
			}
		}
	}
	r.mu.Unlock()
	r.emit(Event{Type: evType, Data: data})
	if first && hook != nil {
		hook()
	}
}

// ranClean reports whether the run ended with a normal, non-cancelled done —
// the finish state that hands the session back to the wake driver (a clean
// turn completed, so anything still queued deserves a wake run).
func (r *Run) ranClean() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finishKind == EventDone && !r.finishCancelled
}

// cancelledReason reports whether the run ended cancelled and, if so, the
// stamped cause: a getter of the field cancelRun wrote (single write
// point), falling back to user_stop when nothing stamped a cause.
// Cancelled=false covers clean finishes and errors — runs with no stop
// notice to persist. Callers read it from the completion path, after finish
// recorded the terminal state.
func (r *Run) cancelledReason() (reason string, cancelled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finishKind != EventDone || !r.finishCancelled {
		return "", false
	}
	if r.stopReason != "" {
		return r.stopReason, true
	}
	return StopReasonUser, true
}

// isDone reports whether the run already emitted its terminal event.
func (r *Run) isDone() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}

// cancelRun cancels the run's context, drops any parked interrupt, and
// stamps WHY the run stopped. It is the single write point for the cause:
// the stamp happens exactly once under the run mutex — the first cancel
// wins the label, and a later cancel (or a no-op repeat) cannot overwrite
// it, so a parked-TTL timer and a user cancel racing in one instruction
// window cannot mislabel the run. A cancelled run will never consume an
// answer, so a late one must fail (answer's done gate — "run already
// finished") instead of returning 200 and emitting a stray resolution
// event into the replay history.
func (r *Run) cancelRun(cause string) {
	r.mu.Lock()
	r.pending = nil
	r.lastCards = nil
	r.buffered = nil
	if cause != "" && r.stopReason == "" {
		r.stopReason = cause
	}
	r.mu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
}

// stopCause returns the stamped stop cause, defaulting to user_stop: the
// done event payload always carries a reason (wire compatibility —
// cancellations without an explicit cause were user stops).
func (r *Run) stopCause() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopReason != "" {
		return r.stopReason
	}
	return StopReasonUser
}
