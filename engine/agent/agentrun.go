// agentrun.go is the Agent type's run loop: Invoke/Resume and the streaming
// entry points over the compiled graph, with the turn budget wired in.
// Graph construction lives in agent.go; the nodes themselves in
// agentnodes.go.

package agent

import (
	"context"
	"fmt"
	"iter"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
	"github.com/projanvil/woca/engine/compact"
)

// Invoke runs the agent to completion and returns the full message transcript
// (system prompt included). A prompt-too-long failure first triggers reactive
// compaction with a single retry (RecoverPromptTooLong semantics); a truncated
// final response is then recovered per RecoverOutputLimit. threadID keys the
// run's checkpoints (resume via Resume with the same threadID); an interrupt
// surfaces as a *lgtypes.GraphInterrupt error carrying the pending request.
//
// EndRun contract: every driver that finishes a run (done, error, or cancel —
// including a parked run that is abandoned) should call EndRun with the run's
// ctx so its speculative bookkeeping is released; a scoped ctx
// (tracing.WithRun) whose run never ends leaks one runCtxs entry per run id.
func (a *Agent) Invoke(ctx context.Context, history []messages.Message, threadID string) ([]messages.Message, error) {
	a.ResetTurnCounter() // one Invoke = one turn for MaxTurns accounting
	// Run-scoped once-hooks (middleware.go): BeforeAgent merges its update
	// into the initial state every attempt of this invocation starts from
	// (the retries below replay it), AfterAgent fires once at the
	// invocation's terminal state — completion, error, or pause.
	ctx = a.beginRunHooks(ctx)
	defer a.finishRunHooks(ctx)
	out, err := a.runTurn(ctx, history, threadID)
	if err != nil {
		if !IsPromptTooLongError(err) {
			return nil, err
		}
		compacted := a.ReactiveCompactHistory(ctx, history)
		if !CompactionShrank(history, compacted) {
			return nil, err // nothing to compact; surface the provider error
		}
		// Single retry on the compacted history — the
		// single-attempt guard: a second prompt-too-long error
		// here is returned as-is.
		history = compacted
		out, err = a.runTurn(ctx, history, threadID)
		if err != nil {
			return nil, err
		}
	}
	return a.RecoverOutputLimit(ctx, history, out, func(ctx context.Context, h []messages.Message) ([]messages.Message, error) {
		return a.runTurn(ctx, h, threadID)
	})
}

// resetThread clears a checkpoint thread so the next fresh-input run starts
// from scratch. The fork applies fresh input on top of a thread's latest
// checkpoint (new-turn semantics); woca's turns always begin from the
// harness-supplied history, so a fresh run wipes the thread first. Pause and
// resume keep the thread (that is the point of it).
func (a *Agent) resetThread(ctx context.Context, threadID string) {
	if a.saver != nil {
		_ = a.saver.DeleteThread(ctx, threadID)
	}
}

// runTurn compacts history and runs one full graph turn.
func (a *Agent) runTurn(ctx context.Context, history []messages.Message, threadID string) ([]messages.Message, error) {
	// Capture the driver-supplied ctx as THE run context for speculative
	// futures (see beginRunCtx) before the graph derives its per-superstep
	// ctxs from it.
	a.beginRunCtx(specRunID(ctx), ctx)
	history = a.CompactHistory(ctx, history)
	// Run-start delivery: input that arrived while idle rides in ahead of
	// the fresh turn. After compaction, so the just-drained items reach the
	// model verbatim instead of being summarized away.
	history = a.prependQueued(ctx, history)
	a.lastThread.Store(threadID)
	a.resetThread(ctx, threadID)
	g := a.currentGraph() // pin: a concurrent def-set rebuild must not swap this run's graph
	// BeforeAgent runs against the invocation's initial state (the assembled
	// messages plus channels) and its update merges into the state the graph
	// starts from; on this invocation's retry attempts the recorded update
	// replays instead of the hooks re-running (applyBeforeAgent).
	state, err := a.applyBeforeAgent(ctx, a.NewState(ctx, history))
	if err != nil {
		return nil, err
	}
	res, err := g.InvokeWithOptions(ctx, state, lggraph.Options{ThreadID: threadID})
	if scope := runHookScopeOf(ctx, a); scope != nil {
		scope.noteGraphRun(res.Values) // arm the after hooks; snapshot the terminal state
	}
	if err != nil {
		return nil, err
	}
	if len(res.Interrupts) > 0 {
		return nil, &lgtypes.GraphInterrupt{Interrupt: res.Interrupts[0]}
	}
	return MessagesFrom(res.Values), nil
}

// Resume answers a pending interrupt on threadID and runs the graph to
// completion, returning the transcript. It is also the cross-process resume
// path: with a durable Saver configured, a process restart can resume the
// thread's latest paused checkpoint (the old ResumeCheckpoint semantics).
// See Invoke for the EndRun contract on run termination.
func (a *Agent) Resume(ctx context.Context, threadID string, resumeValue any) ([]messages.Message, error) {
	// No BeforeAgent here: a resumed run's state injections are already in
	// the checkpointed history (the once-flag rides the invocation — the
	// paused one spent it), so resume only arms the after hooks for THIS
	// invocation's ending.
	ctx = a.beginRunHooks(ctx)
	defer a.finishRunHooks(ctx)
	// See runTurn: capture the driver's ctx as the run context.
	a.beginRunCtx(specRunID(ctx), ctx)
	// Keep LastThreadID in sync with the fresh-run paths (runTurn,
	// streamWithBudget): a cross-process resume enters through here, and the
	// foreground subagent relay derives the child thread from it.
	a.lastThread.Store(threadID)
	// Resolve the run workspace's def set first (populating the wsAgents
	// cache — a cross-process resume starts with a cold one), then refuse
	// resumes whose paused plan references a subagent node that no longer
	// exists: the def was removed or edited under the pause, and falling
	// through to re-execution is never acceptable (design §3.2).
	_ = a.agentsFor(ctx)
	g := a.currentGraph() // pin: see runTurn
	// ε-min entry gate (design §3.5): a crashed execution superstep or a
	// legacy relay-era pause closes the turn with interrupted markers
	// instead of resuming into re-execution. The gate runs before the
	// subagent pre-check on purpose — a diverted turn plans nothing on
	// subagent nodes, so a vanished def cannot strand it.
	if diverted, err := a.closeInterruptedTurn(ctx, g, threadID); err != nil {
		return nil, err
	} else if diverted {
		return a.finishResumedTurn(ctx, g, threadID)
	}
	if err := a.checkResumableSubagents(ctx, threadID); err != nil {
		return nil, err
	}
	res, err := g.InvokeWithOptions(ctx, nil, lggraph.Options{ThreadID: threadID, Resume: encodeResumeValue(resumeValue)})
	if scope := runHookScopeOf(ctx, a); scope != nil {
		scope.noteGraphRun(res.Values) // arm the after hooks; snapshot the terminal state
	}
	if err != nil {
		return nil, err
	}
	if len(res.Interrupts) > 0 {
		return nil, &lgtypes.GraphInterrupt{Interrupt: res.Interrupts[0]}
	}
	return MessagesFrom(res.Values), nil
}

// ResumeCheckpoint resumes a run from its checkpoint thread (requires a
// durable Saver to have been configured). Kept as the cmd --resume-checkpoint
// entry point; threadID is the thread the paused run used.
func (a *Agent) ResumeCheckpoint(ctx context.Context, threadID string, resumeValue any) ([]messages.Message, error) {
	return a.Resume(ctx, threadID, resumeValue)
}

// CurrentModel returns the active chat model (before tool binding).
func (a *Agent) CurrentModel() language.ChatModel {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.model
}

// CurrentModelName returns a display name for the active model (observability
// events; falls back to the struct's type when unnamed).
func (a *Agent) CurrentModelName() string {
	if m, ok := a.CurrentModel().(interface{ Name() string }); ok {
		return m.Name()
	}
	return fmt.Sprintf("%T", a.CurrentModel())
}

// streamModes is the chunk vocabulary the harness consumes: node updates
// (message batches), custom payloads (token/reasoning deltas), and full-state
// values (final transcript and pause detection). Observability does not ride
// task events — it comes from observedNode's node-boundary events.
var streamModes = []lggraph.StreamMode{lggraph.StreamUpdates, lggraph.StreamCustom, lggraph.StreamValues}

// Stream runs the agent on threadID and streams graph progress chunks.
// See Invoke for the EndRun contract on run termination.
func (a *Agent) Stream(ctx context.Context, history []messages.Message, threadID string) iter.Seq2[lggraph.StreamChunk, error] {
	return a.streamWithBudget(ctx, history, threadID, 0)
}

// ResumeStream answers a pending interrupt on threadID and continues the run
// as a chunk stream (the streaming counterpart of Resume). See Invoke for
// the EndRun contract on run termination.
func (a *Agent) ResumeStream(ctx context.Context, threadID string, resumeValue any) iter.Seq2[lggraph.StreamChunk, error] {
	return a.resumeStreamWithBudget(ctx, threadID, resumeValue, 0)
}

// streamWithBudget runs the agent with an explicit recursion (superstep)
// budget for this invocation; 0 uses the compiled default. Goal execute
// cycles run with the doubled goalCycleStepBudget.
func (a *Agent) streamWithBudget(ctx context.Context, history []messages.Message, threadID string, budget int) iter.Seq2[lggraph.StreamChunk, error] {
	// See runTurn: capture the driver-supplied ctx as the run context (the
	// goal execute cycles re-enter here with the goal graph's derived node
	// ctx — beginRunCtx keeps the outer registration).
	a.beginRunCtx(specRunID(ctx), ctx)
	ctx = a.beginRunHooks(ctx) // run-scoped once-hooks; see Invoke
	a.lastThread.Store(threadID)
	before, summaries := compact.EstimateTokens(history), compact.SummaryCount(history)
	history = a.CompactHistory(ctx, history)
	history = a.prependQueued(ctx, history) // run-start delivery; see runTurn
	a.resetThread(ctx, threadID)
	g := a.currentGraph() // pin: see runTurn
	// BeforeAgent merges into the initial state the stream starts from
	// (runTurn's invoke twin); see applyBeforeAgent.
	state, err := a.applyBeforeAgent(ctx, a.NewState(ctx, history))
	if err != nil {
		return errorStream(err)
	}
	stream := g.Stream(ctx, state, lggraph.StreamOptions{
		Options: lggraph.Options{ThreadID: threadID, RecursionLimit: budget},
		Modes:   streamModes,
	})
	out := stream
	if compact.SummaryCount(history) > summaries {
		// The conversation was summarized ahead of this run's first request:
		// say so before the run's own chunks.
		note := lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: CompactionNote{Before: before, After: compact.EstimateTokens(history)}}
		out = func(yield func(lggraph.StreamChunk, error) bool) {
			if yield(note, nil) {
				stream(yield)
			}
		}
	}
	// AfterAgent runs when the stream reaches its end — completion, error,
	// pause, or the consumer walking away (afterAgentStream).
	return a.afterAgentStream(ctx, out)
}

// resumeStreamWithBudget is the interrupt-resume counterpart of
// streamWithBudget, keeping the cycle's budget across a pause. It runs the
// same subagent-node pre-check as Resume (carried Task-6 review ruling): the
// runner's interactive resume enters through ResumeStream, and a paused plan
// referencing a def that no longer exists must fail naming the def instead of
// the executor's generic unknown-node error.
func (a *Agent) resumeStreamWithBudget(ctx context.Context, threadID string, resumeValue any, budget int) iter.Seq2[lggraph.StreamChunk, error] {
	a.beginRunCtx(specRunID(ctx), ctx) // see streamWithBudget
	ctx = a.beginRunHooks(ctx)         // after hooks only — no BeforeAgent on resume; see Resume
	a.lastThread.Store(threadID)       // see Resume
	_ = a.agentsFor(ctx)               // warm the def cache (cross-process resume)
	g := a.currentGraph()              // pin: see streamWithBudget
	// ε-min entry gate (design §3.5), Resume's streaming twin: a crashed
	// execution superstep or a legacy relay-era pause streams its closing
	// model round over the synthesized markers instead of resuming into
	// re-execution. Ahead of the subagent pre-check for the same reason as
	// Resume.
	if diverted, err := a.closeInterruptedTurn(ctx, g, threadID); err != nil {
		return errorStream(err)
	} else if diverted {
		return a.afterAgentStream(ctx, g.Stream(ctx, nil, lggraph.StreamOptions{
			Options: lggraph.Options{ThreadID: threadID, RecursionLimit: budget},
			Modes:   streamModes,
		}))
	}
	if err := a.checkResumableSubagents(ctx, threadID); err != nil {
		return errorStream(err)
	}
	return a.afterAgentStream(ctx, g.Stream(ctx, nil, lggraph.StreamOptions{
		Options: lggraph.Options{
			ThreadID: threadID, Resume: encodeResumeValue(resumeValue), RecursionLimit: budget,
			// Fork v0.13 strict resume (opt-in): a stale/empty/ambiguous
			// answer errors BEFORE any write instead of silently
			// mis-feeding an interrupt — the explicit-over-silent stance
			// woca takes everywhere else. Partial maps stay legal (the
			// unmatched interrupts re-pause natively).
			StrictResume: true,
		},
		Modes: streamModes,
	}))
}

// errorStream is a one-error chunk stream (resumeStreamWithBudget's
// pre-check failure path).
func errorStream(err error) iter.Seq2[lggraph.StreamChunk, error] {
	return func(yield func(lggraph.StreamChunk, error) bool) {
		yield(lggraph.StreamChunk{}, err)
	}
}
