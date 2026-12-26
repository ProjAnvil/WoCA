// agentnodes.go builds the graph's node functions: the model node (LLM
// turns with escalation), the tools node (dispatch + permission gate),
// the observed wrapper that emits span events, and the terminal routing.

package agent

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgruntime "github.com/projanvil/langchain-golang/langgraph/runtime"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
	"github.com/projanvil/woca/engine/agent/queue"
	"github.com/projanvil/woca/engine/model"
	"github.com/projanvil/woca/engine/obslog"
)

// modelNode streams the (tool-bound) model, emitting text deltas and
// accumulating the full message (including tool calls). Tool calls that
// arrive stream-complete are started in the background (streaming tool
// execution) so they overlap with the remaining model output. When the
// model router restarts the stream (transient-error retry or fallback
// model), the restart marker resets the accumulated partial response —
// the tombstone equivalent — and cancels the speculative calls
// dispatched from the failed attempt.
func (a *Agent) modelNode() lggraph.NodeFunc {
	return func(rt lgruntime.Runtime, state map[string]any) (any, error) {
		emit := streamWriter(rt)
		ctx := rt
		msgs := MessagesFrom(state)
		// Record the conversation for Task fork=true (the fork copies
		// the live transcript into the subagent).
		a.setTranscript(msgs)
		// Relevant-memory prefetch (turn-start prefetch): the
		// store is searched in the background while the model streams; the
		// attachments are consumed after tool rounds.
		a.beginMemoryPrefetch(ctx, msgs)
		// Tool-result budget runs before every model request:
		// oversized rounds are preview-replaced so the prompt fits.
		// The transcript/state keeps the originals.
		msgs = ApplyToolResultBudget(msgs, a.toolBudget)
		// Model hooks (the embedding host's plugin surface): request-scoped
		// context injection or a short-circuit reply. Buffered mode (below)
		// keeps the reply replaceable after the stream completes. Wrap-model
		// middleware forces the same hold: the chain may rewrite the reply.
		buffered := len(a.modelHooks) > 0
		hold := buffered || a.hasModelMiddleware()
		var prepend strings.Builder
		if buffered {
			turn := &ModelTurn{Model: a.CurrentModelName(), Prompt: lastHumanPrompt(msgs)}
			for _, h := range a.modelHooks {
				res := h.BeforeModel(ctx, turn)
				if res.Reply != nil {
					txt := res.Reply.Text
					if emit != nil && txt != "" {
						emit(txt)
					}
					return map[string]any{"messages": []messages.Message{messages.AI(txt)}}, nil
				}
				if res.PrependContext != "" {
					prepend.WriteString(strings.TrimSpace(res.PrependContext) + "\n")
				}
			}
			if prepend.String() != "" {
				msgs = withInjectedContext(msgs, prepend.String())
			}
		}
		// runStream is the real model call — the existing streaming loop —
		// lifted into a closure so the middleware chain (below) can wrap
		// exactly this, and the plain path can run it unchanged. It streams
		// the model it is handed: the plain path passes the a.boundModel
		// snapshot, the middleware path passes what the (possibly
		// rewritten) request resolved to (middleware.go's prepareModelCall).
		runStream := func(ctx context.Context, bound language.ChatModel, callMsgs []messages.Message) (messages.Message, error) {
			stream, err := bound.Stream(ctx, callMsgs)
			if err != nil {
				return messages.Message{}, err
			}
			defer func() { _ = stream.Close() }()

			// WrapModelStreamHook composition for THIS call (fresh state
			// per model call, per the fork's invokeModelStreaming). nil
			// with no stream middleware: the emission sites below stay
			// byte-identical to the un-instrumented loop.
			deltaTransform := a.streamDeltaTransform()

			var full messages.Message
			var specIDs []string
			for {
				chunk, ok, err := stream.Next(ctx)
				if err != nil {
					return messages.Message{}, err
				}
				if !ok {
					break
				}
				if model.IsRestartChunk(chunk) {
					// The failed attempt's partial response is discarded:
					// reset the accumulation and abort its speculative calls
					// (within this run's registry bucket).
					if len(specIDs) > 0 {
						a.spec.cancel(specRunID(ctx), specIDs...)
						specIDs = nil
					}
					full = messages.Message{}
					if emit != nil {
						emit("\n[" + model.RestartReason(chunk) + "]\n")
					}
					continue
				}
				if text := TextDelta(chunk); text != "" && emit != nil && !hold {
					// Text deltas only: reasoning deltas and restart
					// markers below stay raw (the fork scopes the stream
					// transform to text-delta blocks,
					// create_agent.go:3398-3406). Empty transformed text
					// suppresses the emission — the PII redaction case —
					// while the raw chunk still feeds the accumulation.
					if deltaTransform != nil {
						text = deltaTransform(text)
					}
					if text != "" {
						emit(text)
					}
				}
				if r := ReasoningDeltaText(chunk); r != "" && emit != nil {
					emit(ReasoningDelta{Text: r})
				}
				MergeStreamChunks(&full, chunk)
				// Slice-only streaming (langchain v0.16.0) never emits
				// assembled calls, so dispatch from the merged ToolCalls: a
				// call is ready once its accumulated args parse (Args
				// non-nil). Buffered mode (model hooks or middleware
				// installed) holds tool calls for the tools node: the
				// reply may be replaced wholesale downstream.
				for _, tc := range full.ToolCalls {
					if hold || tc.ID == "" || tc.Args == nil {
						continue
					}
					if slices.Contains(specIDs, tc.ID) {
						continue
					}
					if a.dispatchSpeculative(ctx, tc) {
						specIDs = append(specIDs, tc.ID)
					}
				}
			}
			if full.Role == "" {
				full = messages.AI("")
			}
			// The stream is done: strip the fragment accumulator blocks
			// before the reply leaves the node.
			FinishToolCallMerge(&full)
			// The assembled reply carries the transformed text (the fork's
			// applyDeltaTransform): state, the wrap chain, and downstream
			// hooks see a message consistent with the streamed deltas —
			// the raw accumulation never leaves the call.
			if deltaTransform != nil {
				full = applyDeltaTransform(full, deltaTransform)
			}
			// Session usage accounting (cost tracking): fold this call's
			// reported tokens into the running totals for /cost. Recorded
			// here — at the real call — so a downstream rewrite of the
			// reply text cannot lose the accounting.
			a.usage.recordUsage(full.UsageMetadata)
			if a.obs != nil {
				a.obs.LogUsage(a.CurrentModelName(), full.UsageMetadata)
			}
			return full, nil
		}
		if a.hasModelMiddleware() {
			update, err := a.runModelMiddleware(ctx, state, msgs, runStream)
			if err != nil {
				return nil, err
			}
			final := update["messages"].([]messages.Message)
			// The chain held the stream's text: emit the (possibly
			// rewritten) reply once, whole.
			//
			// Deprecated ModelHooks still run under a middleware chain:
			// BeforeModel ran ahead of it (the buffered block above);
			// AfterModel sees the post-chain result — the legacy surface
			// observes the final reply, not the raw one, so installing
			// middleware cannot silently disable it.
			if buffered && len(final) > 0 {
				reply := &ModelReply{Text: final[0].Content}
				for _, tc := range final[0].ToolCalls {
					reply.ToolCalls = append(reply.ToolCalls, ToolCallInfo{ID: tc.ID, Name: tc.Name, Args: tc.Args})
				}
				turn := &ModelTurn{Model: a.CurrentModelName(), Prompt: lastHumanPrompt(msgs)}
				for _, h := range a.modelHooks {
					if r := h.AfterModel(ctx, turn, reply); r != nil {
						reply = r
					}
				}
				if reply.Text != final[0].Content {
					replaced := final[0]
					replaced.Content = reply.Text
					final[0] = replaced
				}
				update["messages"] = final
			}
			if emit != nil && len(final) > 0 && final[0].Content != "" {
				emit(final[0].Content)
			}
			if h := a.hooksFor(ctx); h != nil && len(final) > 0 && (final[0].Content != "" || len(final[0].ToolCalls) > 0) {
				resp := final[0].Content
				go func() { _ = h.PostSampling(context.WithoutCancel(ctx), resp) }()
			}
			// ResponseObservers: PostSampling's Go twin, same async posture.
			if len(final) > 0 && (final[0].Content != "" || len(final[0].ToolCalls) > 0) {
				a.observeResponseAsync(ctx, final[0].Content)
			}
			return update, nil
		}
		// Snapshot the bound model under a.mu: SetModel and tool refreshes
		// swap it concurrently (settings API, plugin toggles).
		a.mu.Lock()
		bound := a.boundModel
		a.mu.Unlock()
		full, err := runStream(ctx, bound, msgs)
		if err != nil {
			return nil, err
		}
		if buffered {
			reply := &ModelReply{Text: full.Content}
			for _, tc := range full.ToolCalls {
				reply.ToolCalls = append(reply.ToolCalls, ToolCallInfo{ID: tc.ID, Name: tc.Name, Args: tc.Args})
			}
			turn := &ModelTurn{Model: a.CurrentModelName(), Prompt: lastHumanPrompt(msgs)}
			for _, h := range a.modelHooks {
				if r := h.AfterModel(ctx, turn, reply); r != nil {
					reply = r
				}
			}
			if reply.Text != full.Content {
				// Replacement is a text transformation: the model's tool
				// intents are structural, not prose, so they survive (gate
				// tool calls with a ToolGuard instead). Usage metadata from
				// the real call stays for accounting.
				replaced := messages.AI(reply.Text)
				replaced.UsageMetadata = full.UsageMetadata
				replaced.ToolCalls = full.ToolCalls
				full = replaced
			}
			if emit != nil && full.Content != "" {
				emit(full.Content)
			}
		}
		// PostSampling hooks analyze the response asynchronously
		// (post-sampling evaluators); detached from the stream ctx so
		// graph teardown does not kill an in-flight analysis.
		if h := a.hooksFor(ctx); h != nil && (full.Content != "" || len(full.ToolCalls) > 0) {
			resp := full.Content
			go func() { _ = h.PostSampling(context.WithoutCancel(ctx), resp) }()
		}
		// ResponseObservers: PostSampling's Go twin, same async posture.
		if full.Content != "" || len(full.ToolCalls) > 0 {
			a.observeResponseAsync(ctx, full.Content)
		}
		return map[string]any{"messages": []messages.Message{full}}, nil
	}
}

// streamWriter adapts the fork's StreamCustom carrier into the emit-callback
// shape woca's nodes use: nil (no-op) when streaming is not active, matching
// the old engine's nil-emit contract for non-streaming Invoke.
func streamWriter(rt lgruntime.Runtime) func(any) {
	w := lggraph.StreamWriterFromContext(rt)
	if w == nil {
		return func(any) {}
	}
	return func(v any) { w(v) }
}

// observedNode wraps one node with observability: a start event on entry,
// then end / interrupt / error on exit, mirroring the phase vocabulary the
// obslog store records as session traces. The fork runtime has no compile-
// time observer hook, so the agent emits from the node boundary instead.
func (a *Agent) observedNode(graphName, nodeName string, fn lggraph.NodeFunc) lggraph.NodeFunc {
	if a.obs == nil {
		return fn
	}
	return func(rt lgruntime.Runtime, state map[string]any) (out any, err error) {
		a.obs.ObserveNode(obslog.NodeEvent{Graph: graphName, Node: nodeName, Phase: obslog.PhaseStart, Values: state})
		start := time.Now()
		defer func() {
			ev := obslog.NodeEvent{Graph: graphName, Node: nodeName, Update: out, DurationMS: float64(time.Since(start).Nanoseconds()) / 1e6}
			switch {
			case err != nil:
				ev.Phase, ev.Err = obslog.PhaseError, err.Error()
			default:
				ev.Phase = obslog.PhaseEnd
			}
			if r := recover(); r != nil {
				if gi, ok := r.(*lgtypes.GraphInterrupt); ok {
					a.obs.ObserveNode(obslog.NodeEvent{
						Graph: graphName, Node: nodeName, Phase: obslog.PhaseInterrupt,
						DurationMS: ev.DurationMS, Err: gi.Error(),
					})
				} else {
					a.obs.ObserveNode(obslog.NodeEvent{
						Graph: graphName, Node: nodeName, Phase: obslog.PhaseError,
						DurationMS: ev.DurationMS, Err: fmt.Sprint(r),
					})
				}
				panic(r)
			}
			a.obs.ObserveNode(ev)
		}()
		return fn(rt, state)
	}
}

// toolsNode executes the batch's tool calls from the decisions the hooks and
// approval supersteps committed to graph state. It runs NO gate logic and
// raises NO interrupts of any kind (design §3.1: the pre-Task-7
// execution-phase interrupts — the foreground Task relay and the batch memo
// they needed — are gone; a tool calling lggraph.Interrupt mid-execution now
// degrades to that call's error result). Fanout-marked calls are skipped:
// their results arrive from the subagent subgraph tasks route2 dispatched
// alongside this node.
func (a *Agent) toolsNode() lggraph.NodeFunc {
	return func(rt lgruntime.Runtime, state map[string]any) (any, error) {
		ctx := rt
		msgs := MessagesFrom(state)
		if len(msgs) == 0 {
			return nil, nil
		}
		last := msgs[len(msgs)-1]
		if last.Role != messages.RoleAI || len(last.ToolCalls) == 0 {
			return nil, nil
		}

		calls := last.ToolCalls
		ds := decisionsFrom(state)
		// Legacy guard (audit C1, spec §3.5): a checkpoint whose pending
		// interrupt addresses the tools node predates the decisions channel
		// — resuming it must NEVER execute ungated. In the new topology every
		// legal entry into this node carries a decision for each call of the
		// batch (hooks writes the table, approval merges the asks, and both
		// persist in the resumed state), so a missing table (or a missing
		// entry) is by construction a pre-upgrade checkpoint: synthesize
		// interrupted markers for the whole batch and close out the round.
		if missingDecision(ds, calls) {
			results := legacyMarkers(calls)
			return map[string]any{"messages": results}, nil
		}
		// Defensive twin of the guard: an unresolved ask reaching this node
		// means corrupted state (the approval node merges every ask). Fail
		// closed rather than executing an undecided call.
		if ds.hasPendingAsk(calls) {
			results := make([]messages.Message, len(calls))
			for i, call := range calls {
				results[i] = messages.Tool(call.ID, "Error: permission decision missing (interrupted); the call was not executed.")
			}
			return map[string]any{"messages": results}, nil
		}

		// Speculative futures are resolved within THIS run's registry bucket:
		// call ids are unique only per conversation, so a bare-id lookup
		// would let a concurrent run consume a sibling's future.
		specRun := specRunID(ctx)
		// Fanout-marked calls produce no result here: the subgraph tasks of
		// this superstep carry them. A STALE mark (its def vanished between
		// the approval and routing supersteps — see routeTools) has no Send,
		// so this node synthesizes the loud error instead.
		exec := make([]messages.ToolCall, 0, len(calls))
		execIdx := make(map[string]int, len(calls))
		// A Fanout-marked call's result arrives from its Send. The mark is
		// STALE when routeTools could not emit the Send (the def vanished
		// between the approval and routing supersteps) — the call errors
		// here. The check deliberately uses the registry SNAPSHOT without
		// the routing path's flush: a def re-added mid-round takes effect
		// next round, so this round's dropped call can never silently lose
		// its result to a rebuilt registry.
		staleFanouts := make(map[string]string)
		for _, call := range calls {
			if d, ok := ds.PerCall[call.ID]; ok && d.Fanout != "" {
				if a.childReg().lookup(d.Fanout) == nil {
					staleFanouts[call.ID] = d.Fanout
				}
				continue // results arrive from the Send (or the stale-mark error below)
			}
			execIdx[call.ID] = len(exec)
			exec = append(exec, call)
		}

		// Per-index result slots: goroutines write only their own index, so
		// the post-Wait reads are race-free (the historical pattern).
		out := make([]messages.Message, len(exec))
		var consumedFutures []string
		// runCall is one call's execution: the recover-wrapped body shared
		// by every dispatch shape below.
		runCall := func(i int, call messages.ToolCall, d callDecision) {
			defer func() {
				if rec := recover(); rec != nil {
					// Execution-phase interrupts no longer exist: a tool
					// panicking GraphInterrupt degrades to its error
					// result (the gates own every legal pause).
					if gi, ok := rec.(*lgtypes.GraphInterrupt); ok {
						out[i] = messages.Tool(call.ID,
							fmt.Sprintf("Error: tool %q attempted an in-execution pause (%v); execution-phase interrupts are not supported — route the pause through a gate", call.Name, gi.Interrupt.Value))
						return
					}
					stack := debug.Stack()
					if len(stack) > 2048 {
						stack = stack[:2048]
					}
					out[i] = messages.Tool(call.ID, fmt.Sprintf("Error: tool %q panicked: %v\n%s", call.Name, rec, stack))
				}
			}()
			observeTool(ctx, ToolEvent{Phase: ToolPhaseStart, CallID: call.ID, Name: call.Name, Args: call.Args})
			started := time.Now()
			tctx := withToolCallID(ctx, call.ID)
			// Wrap-tool middleware wraps pure execution — the permission
			// decision (d.Run) has already been made upstream; a rewrite
			// here changes args, result, or the implementation, not the
			// gate. A wrapped result carries its content only: execution
			// metadata (exit codes and the like) belongs to the real
			// execute path middleware may have bypassed.
			var res coretools.Result
			if a.hasToolMiddleware() {
				wrapped, werr := a.runToolMiddleware(tctx, state, call, func(c context.Context, name string, args map[string]any) messages.Message {
					r := a.execute(c, name, args)
					return messages.Tool(call.ID, r.Content)
				})
				if werr != nil {
					out[i] = messages.Tool(call.ID, fmt.Sprintf("Error: %v", werr))
					return
				}
				res = coretools.Result{Content: wrapped.Content}
			} else {
				res = a.execute(tctx, call.Name, call.Args)
			}
			content := res.Content
			observeTool(ctx, toolEndEvent(call, content, time.Since(started)))
			if d.PreFeedback != "" {
				content = d.PreFeedback + "\n" + content
			}
			if len(a.toolGuards) > 0 {
				if fb := a.guardsAfterTool(ctx, call, content); fb != "" {
					content += "\n" + fb
				}
			}
			if h := a.hooksFor(ctx); h != nil {
				if p, err := h.PostToolUse(ctx, call.Name, call.Args, content); err == nil && p.Feedback != "" {
					content += "\n" + p.Feedback
				}
			}
			out[i] = toolMessageFromResult(call.ID, content, &res)
		}
		// Same-batch file-mutation serialization (deepagents borrow, woca's
		// stance): deepagents rejects a batch with two filesystem writes;
		// woca runs batches concurrently, so two writes to ONE path raced —
		// both read the same base content and the later write silently
		// clobbered the earlier edit. Calls mutating the same path run
		// sequentially in call order; disjoint calls keep the historical
		// per-call parallelism.
		type queuedCall struct {
			i    int
			call messages.ToolCall
			d    callDecision
		}
		var unkeyed []queuedCall
		chains := make(map[string][]queuedCall)
		for i, call := range exec {
			if f := a.spec.get(specRun, call.ID); f != nil {
				out[i] = f.wait()
				consumedFutures = append(consumedFutures, call.ID)
				continue
			}
			d := ds.PerCall[call.ID]
			if d.Override != nil {
				out[i] = messages.Tool(call.ID, d.Override.Content)
				// The permission layer refused (or pre-answered) the call:
				// it never starts — one end-denied event carries the refusal.
				observeTool(ctx, ToolEvent{Phase: ToolPhaseEnd, CallID: call.ID, Name: call.Name,
					Denied: true, Result: TruncateToolContent(d.Override.Content, 200)})
				continue
			}
			if !d.Run {
				out[i] = messages.Tool(call.ID, "Error: permission denied")
				continue
			}
			q := queuedCall{i: i, call: call, d: d}
			if key := fileMutationKey(call); key != "" {
				chains[key] = append(chains[key], q)
				continue
			}
			unkeyed = append(unkeyed, q)
		}
		var wg sync.WaitGroup
		for _, q := range unkeyed {
			wg.Go(func() { runCall(q.i, q.call, q.d) })
		}
		for _, chain := range chains {
			wg.Go(func() {
				for _, q := range chain {
					runCall(q.i, q.call, q.d)
				}
			})
		}
		wg.Wait()
		// Assemble the batch's messages in call order: executed results plus
		// the stale-fanout errors in their calls' positions.
		results := make([]messages.Message, 0, len(calls))
		for _, call := range calls {
			if node, stale := staleFanouts[call.ID]; stale {
				results = append(results, messages.Tool(call.ID,
					fmt.Sprintf("Error: subagent node %q disappeared mid-run (definition removed or changed); the call did not run", node)))
				continue
			}
			if ds.PerCall[call.ID].Fanout != "" {
				continue // carried by the Send
			}
			results = append(results, out[execIdx[call.ID]])
		}
		// Results are merged into state: retire the consumed futures.
		for _, id := range consumedFutures {
			a.spec.consume(specRun, id)
		}
		// Mid-turn user input: anything queued while
		// the tools ran is appended strictly after the result batch — the API
		// forbids interleaving tool results with user messages — so the model
		// addresses it in this turn. Drained after execution, so input
		// submitted during the tools' run is included; an interrupt-resume
		// re-execution drains an already-emptied queue and adds nothing. The
		// drain is scoped to the run's session; other sessions' items stay
		// queued ("" drains everything — the single-session callers).
		for _, q := range a.inputs.Drain(sessionFromCtx(ctx)) {
			results = append(results, queue.Format(q))
		}
		// Kick off the async tool-use summary: UI-only, generated
		// in the background with the summarizer while the next model round
		// runs; consumed via TakeReadyToolUseSummaries.
		a.beginToolUseSummary(ctx, calls, results, last.Content)
		// Periodic task summary: refresh what the agent is
		// working on every few rounds.
		a.maybeBeginTaskSummary(ctx, msgs)
		// Relevant-memory attachments: consume the turn's
		// prefetch after the result batch.
		results = append(results, a.takeMemoryAttachments(ctx)...)
		// Todo-state re-injection: refresh the run's todo
		// snapshot after the result batch when it changed since
		// the last injection — the list lives in the registry,
		// outside the conversation, and long multi-round runs
		// would otherwise lose track of it.
		results = append(results, a.takeTodoSnapshot(ctx)...)
		// Between-turn tool refresh: re-collect extra tools so
		// hot-added ones are available in the next round. Non-blocking: a
		// slow MCP re-list runs in the background (singleflight-deduped,
		// TTL-throttled) and the swap commits when it lands.
		a.maybeRefreshTools(ctx)
		// MaxTurns: this tool round completes a model round; at
		// the cap, append the marker and short-circuit to END — the tools
		// node otherwise has an unconditional edge back to the model. A
		// meta-carrying subagent child short-circuits to its child-exit
		// terminal instead (the report must still backfill).
		a.turns.mu.Lock()
		a.turns.count++
		atCap := a.maxTurns > 0 && a.turns.count >= a.maxTurns
		rounds := a.turns.count
		a.turns.mu.Unlock()
		if atCap {
			results = append(results, messages.Human(maxTurnsMarker(rounds)))
			return &lgtypes.Command{Update: map[string]any{"messages": results}, Goto: a.terminalGoto(state)}, nil
		}
		return map[string]any{"messages": results}, nil
	}
}

// terminalGoto is the MaxTurns short-circuit destination: the child-exit
// terminal for a meta-carrying subagent child (its report backfills through
// the parent command), END everywhere else.
func (a *Agent) terminalGoto(state map[string]any) []any {
	if a.subagent && subagentMetaFrom(state).ParentCallID != "" {
		return []any{nodeChildExit}
	}
	return []any{lgtypes.END}
}

// checkPermission is the direct-call permission seam (unit tests and
// non-graph callers): the pure evaluation of evalPermission, with the ask
// arm surfaced as an in-graph interrupt when one is active (outside a graph
// run the interrupt guard panics, as the direct tests pin). The production
// gate no longer runs here — the hooks node derives decisions from
// evalPermission and the approval node asks (see approval.go).
func (a *Agent) checkPermission(ctx context.Context, call messages.ToolCall) (bool, error) {
	allow, ask := a.evalPermission(ctx, call)
	if !ask {
		return allow, nil
	}
	return a.askPermission(ctx, call)
}
