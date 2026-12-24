// agent/goalgraph.go compiles the goal loop as a StateGraph — assess,
// execute, evaluate nodes with cycle and token budgets, verdict
// parsing, and the GoalDelta/GoalNote event vocabulary.

package agent

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgruntime "github.com/projanvil/langchain-golang/langgraph/runtime"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
)

// The goal graph: an explicit langgraph orchestration of the
// persistent-objective loop.
//
//	assess → execute → evaluate ─┬─ (active)   → assess (next cycle)
//	                              └─ (terminal) → END
//
// assess and evaluate are focused single model calls (no tools); execute is a
// node that runs the REAL agent graph (model ⇄ tools, permissions, hooks,
// compaction) as a nested execution on the live session history, forwarding
// its deltas so the harness renders goal cycles exactly like a normal run.
// evaluate is the verification gate: a skeptical evaluator must confirm any
// completion claim with evidence before the goal may complete. Interrupts
// raised inside execute (permissions, AskUserQuestion) pause the outer goal
// graph via lggraph.Interrupt carrying the same payload; the answer feeds the
// inner graph's resume (Options.Resume on the stashed inner thread), so
// human-in-the-loop approvals work mid-cycle.

const (
	goalNodeAssess   = "assess"
	goalNodeExecute  = "execute"
	goalNodeEvaluate = "evaluate"
)

// GoalDelta forwards one message produced inside a goal execute cycle (tool
// calls, tool results) through the goal graph's custom stream so UI renderers
// can display goal-cycle tool use live, exactly like a normal run.
type GoalDelta struct {
	Message messages.Message
}

// GoalNote is one fragment of goal-loop narration: cycle banners, verdict
// lines, cut notices, and the executor's streamed answer text inside a cycle.
// It is deliberately NOT a chat delta — intermediate cycle chatter must not
// read as assistant replies. Renderers surface it as loop progress (a dim
// status line, a collapsed card), never as the run's answer; the unified
// GoalFinalReply is the only goal text that reaches the chat.
type GoalNote struct {
	Text string
}

// GoalFinalReply is the single unified chat reply of a goal run: the
// executor's last substantive answer of the final cycle (for research-style
// goals that text is the actual deliverable) plus the terminal status report.
// Emitted exactly once, when the loop reaches a terminal state — the
// buffer-then-verify-then-answer shape Codex goal mode and Claude Code /goal
// use for their autonomous loops.
type GoalFinalReply struct {
	Text string
}

// goalInterrupts extracts the pause interrupts from an updates- or
// values-chunk payload, or nil when the chunk is not a pause.
func goalInterrupts(mode lggraph.StreamMode, payload any) []lgtypes.Interrupt {
	switch mode {
	case lggraph.StreamUpdates:
		updates, _ := payload.(map[string]any)
		intrs, _ := updates[lgcheckpoint.ReservedInterrupt].([]lgtypes.Interrupt)
		return intrs
	case lggraph.StreamValues:
		state, _ := payload.(map[string]any)
		intrs, _ := state[lgcheckpoint.ReservedInterrupt].([]lgtypes.Interrupt)
		return intrs
	}
	return nil
}

// GoalStream starts the goal loop over the session history and streams its
// progress. The harness pumps the returned chunk iterator like Agent.Stream,
// renders chunks, and resolves pauses via GoalResume.
func (a *Agent) GoalStream(ctx context.Context, history []messages.Message) (iter.Seq2[lggraph.StreamChunk, error], error) {
	a.goal.mu.Lock()
	if a.goal.goal == nil {
		a.goal.mu.Unlock()
		return nil, fmt.Errorf("agent: no goal set")
	}
	if a.goal.goal.Status != GoalActive {
		a.goal.mu.Unlock()
		return nil, fmt.Errorf("agent: goal is %s (resume it first)", a.goal.goal.Status)
	}
	if a.goal.running {
		a.goal.mu.Unlock()
		return nil, fmt.Errorf("agent: goal loop is already running")
	}
	g := a.buildGoalGraph(a.goal.goal.MaxCycles)
	a.goal.runID++
	run := a.goal.runID
	a.goal.graph = g
	a.goal.thread = fmt.Sprintf("goal-%d-%d", run, time.Now().UnixNano())
	a.goal.running = true
	a.goal.pendingValue = nil
	a.goal.mu.Unlock()

	// Capture the driver-supplied ctx as THE run context for speculative
	// futures (see beginRunCtx): the goal execute cycles re-enter
	// streamWithBudget with the goal graph's derived node ctx, which dies
	// when this goal stream's iterator ends.
	a.beginRunCtx(specRunID(ctx), ctx)
	return a.goalChunkStream(ctx, history, g, run), nil
}

// GoalResume continues a goal loop paused at an interrupt, feeding answer
// back into the paused outer goal graph (which re-enters the execute node,
// where the answer reaches the inner agent graph's resume). The resumed
// stream keeps the same run id (it is the same run).
func (a *Agent) GoalResume(ctx context.Context, answer any) (iter.Seq2[lggraph.StreamChunk, error], error) {
	a.goal.mu.Lock()
	g := a.goal.graph
	running := a.goal.running
	thread := a.goal.thread
	a.goal.mu.Unlock()
	if g == nil || !running {
		return nil, fmt.Errorf("agent: no goal run in flight")
	}
	a.beginRunCtx(specRunID(ctx), ctx) // see GoalStream
	return func(yield func(lggraph.StreamChunk, error) bool) {
		paused := false
		defer func() {
			if !paused {
				a.endGoalRun()
			}
		}()
		for c, err := range g.Stream(ctx, nil, lggraph.StreamOptions{
			Options: lggraph.Options{ThreadID: thread, Resume: encodeResumeValue(answer)},
			Modes:   streamModes,
		}) {
			if err == nil && len(goalInterrupts(c.Mode, c.Payload)) > 0 {
				paused = true
			}
			if !yield(c, err) {
				return
			}
		}
	}, nil
}

// GoalRunID returns the id of the goal run in flight (0 when none). The
// runner captures it right after GoalStream and passes it to
// AbandonGoalRun when it exits.
func (a *Agent) GoalRunID() uint64 {
	a.goal.mu.Lock()
	defer a.goal.mu.Unlock()
	if !a.goal.running {
		return 0
	}
	return a.goal.runID
}

// AbandonGoalRun releases the goal-run bookkeeping if run is still the
// current goal run. The runner calls it on every exit path so an abandoned
// loop (error, cancellation, an interrupt nobody answers) cannot leave the
// agent reporting "already running" forever. Stale calls (a newer goal run
// already took over) are ignored.
func (a *Agent) AbandonGoalRun(run uint64) {
	if run == 0 {
		return
	}
	a.goal.mu.Lock()
	defer a.goal.mu.Unlock()
	if a.goal.runID != run {
		return
	}
	a.goal.running = false
	a.goal.pendingValue = nil
	a.goal.graph = nil
}

// goalChunkStream wraps the goal graph's fresh-input stream, clearing the
// goal-run bookkeeping when the stream reaches a terminal state. A pause
// (interrupt chunk) keeps the run alive so GoalResume can continue it; an
// abandoned pump (consumer break) releases it.
func (a *Agent) goalChunkStream(ctx context.Context, history []messages.Message, g *lggraph.CompiledGraph, run uint64) iter.Seq2[lggraph.StreamChunk, error] {
	return func(yield func(lggraph.StreamChunk, error) bool) {
		a.goal.mu.Lock()
		thread := a.goal.thread
		a.goal.mu.Unlock()
		paused := false
		defer func() {
			if !paused {
				a.AbandonGoalRun(run)
			}
		}()
		for c, err := range g.Stream(ctx, a.NewState(ctx, history), lggraph.StreamOptions{
			Options: lggraph.Options{ThreadID: thread},
			Modes:   streamModes,
		}) {
			if err == nil && len(goalInterrupts(c.Mode, c.Payload)) > 0 {
				paused = true
			}
			if !yield(c, err) {
				return
			}
		}
	}
}

func (a *Agent) endGoalRun() {
	a.goal.mu.Lock()
	a.goal.running = false
	a.goal.pendingValue = nil
	a.goal.graph = nil
	a.goal.mu.Unlock()
}

// buildGoalGraph compiles the assess → execute → evaluate loop. The recursion
// limit bounds dispatches, not cycles; each cycle costs three dispatches. The
// in-memory Saver backs the outer pauses (interrupts) with per-run threads.
func (a *Agent) buildGoalGraph(maxCycles int) *lggraph.CompiledGraph {
	g := lggraph.NewStateGraph()
	g.AddReducer("messages", messagesChannel)
	g.AddNode(goalNodeAssess, a.observedNode("goal", goalNodeAssess, a.goalAssessNode()))
	g.AddNode(goalNodeExecute, a.observedNode("goal", goalNodeExecute, a.goalExecuteNode()))
	g.AddNode(goalNodeEvaluate, a.observedNode("goal", goalNodeEvaluate, a.goalEvaluateNode()))
	g.AddEdge(goalNodeAssess, goalNodeExecute)
	g.AddEdge(goalNodeExecute, goalNodeEvaluate)
	g.AddConditionalEdges(goalNodeEvaluate, a.goalRoute)
	g.SetEntryPoint(goalNodeAssess)
	limit := maxCycles*3 + 8
	cg, err := g.Compile(
		lggraph.WithRecursionLimit(limit),
		lggraph.WithCheckpointer(lgcheckpoint.NewMemorySaver()),
	)
	if err != nil {
		// The graph is valid by construction; a compile failure is a bug.
		panic(fmt.Sprintf("agent: compile goal graph: %v", err))
	}
	return cg
}

// answerDanglingToolCalls appends synthetic tool results when the cycle was cut
// between the model and tools nodes, leaving a trailing AI message whose tool
// calls never ran. Without this the salvaged transcript is rejected by
// OpenAI-compatible providers (a tool_call message must be followed by its
// tool results before the next human message).
func answerDanglingToolCalls(msgs []messages.Message) []messages.Message {
	if len(msgs) == 0 {
		return msgs
	}
	last := msgs[len(msgs)-1]
	if last.Role != messages.RoleAI || len(last.ToolCalls) == 0 {
		return msgs
	}
	out := append([]messages.Message(nil), msgs...)
	for _, tc := range last.ToolCalls {
		out = append(out, messages.Tool(tc.ID,
			"Error: this tool call never ran — the goal cycle was cut short by the agent graph's recursion limit."))
	}
	return out
}

// isRecursionLimit reports whether err is the graph runtime's typed
// recursion (superstep) limit error (the fork's GraphRecursionError). A
// limit hit is a soft cycle boundary — the work done so far is salvaged and
// evaluated — never a hard failure of the goal loop.
func isRecursionLimit(err error) bool {
	_, ok := errors.AsType[*lgtypes.GraphRecursionError](err)
	return ok
}

// goalCycleStepBudget is the recursion (superstep) budget one goal execute
// cycle runs the inner agent graph with: double the interactive turn limit.
// Goal cycles are long autonomous runs and get a longer leash than a chat
// turn; hitting the budget is a soft cut (salvage + evaluate), so any finite
// value is safe. The per-invocation override (lggraph.Options.RecursionLimit)
// lets the one compiled agent graph serve turns and cycles at different
// budgets — with the default turn limit of 100 (four supersteps per round
// since the hooks/approval split), a cycle gets 200 supersteps (≈ 50
// model⇄tools rounds).
func goalCycleStepBudget(turnLimit int) int {
	if turnLimit <= 0 {
		turnLimit = 100 // agent.New's default superstep limit (≈25 rounds)
	}
	return 2 * turnLimit
}

// goalRoute ends the loop unless the goal is still active (the evaluate node
// applies every terminal transition itself).
func (a *Agent) goalRoute(rt lgruntime.Runtime, _ map[string]any) ([]any, error) {
	a.goal.mu.Lock()
	g := a.goal.goal
	a.goal.mu.Unlock()
	if g == nil || g.Status != GoalActive {
		return []any{lgtypes.END}, nil
	}
	return []any{goalNodeAssess}, nil
}

// goalCycleMsg builds the deterministic <goal-cycle> human message that seeds
// each execute cycle. It must be byte-identical across a resume re-entry.
func goalCycleMsg(cycle int, maxCycles int, objective, assessment string, tokensUsed, maxTokens int64) messages.Message {
	var b strings.Builder
	fmt.Fprintf(&b, "<goal-cycle %d>\n", cycle)
	b.WriteString("You are autonomously pursuing this goal:\n\n" + objective + "\n\n")
	b.WriteString("Plan and status from the assessment stage:\n\n" + assessment + "\n\n")
	b.WriteString("Work on this cycle's actions now. Use tools to make real changes and verify them (run tests, read files). " +
		"Before finishing the cycle call UpdateGoal: action \"progress\" with what you did, action \"claim_complete\" with evidence if you believe the goal is fully achieved " +
		"(an independent evaluator will verify), or action \"blocked\" with the reason if you cannot proceed.\n")
	fmt.Fprintf(&b, "Budget: cycle %d of %d · %s of %s tokens used.\n", cycle, maxCycles, formatTokens(tokensUsed), formatTokens(maxTokens))
	b.WriteString("</goal-cycle>")
	return messages.Human(b.String())
}

// FormatGoalTokens renders a token count compactly for UIs (1200000 → "1M").
func FormatGoalTokens(n int64) string { return formatTokens(n) }

func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dk", n/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// GoalReportWrap marks a persisted AI message as the goal run's unified final
// reply. Display layers strip the markers and render the content as the
// single assistant bubble of the run.
func GoalReportWrap(text string) string {
	return "<goal-report>\n" + text + "\n</goal-report>"
}

// goalUnifiedReply composes the run's single chat reply: the executor's last
// substantive answer of the final cycle (for research-style goals it is the
// actual deliverable, not the status footer) followed by the terminal report.
func goalUnifiedReply(cycleMsgs []messages.Message, report string) string {
	last := ""
	for _, m := range cycleMsgs {
		if m.Role == messages.RoleAI && strings.TrimSpace(m.Content) != "" {
			last = m.Content
		}
	}
	last = strings.TrimSpace(last)
	if last == "" || strings.Contains(report, last) {
		return report
	}
	return last + "\n\n---\n\n" + report
}

// goalResetClaim clears an unverified completion claim so the executor must
// re-claim (and re-provide evidence) next cycle.
func (a *Agent) goalResetClaim() {
	a.goal.mu.Lock()
	g := a.goal.goal
	if g != nil && g.Claimed {
		g.Claimed = false
		g.UpdatedAt = time.Now()
	}
	a.goal.mu.Unlock()
}

// goalStall counts consecutive no-tool cycles; it reports true at the limit.
func (a *Agent) goalStall() bool {
	a.goal.mu.Lock()
	defer a.goal.mu.Unlock()
	if a.goal.goal == nil {
		return false
	}
	a.goal.goal.stalls++
	return a.goal.goal.stalls >= 2
}

func (a *Agent) goalClearStall() {
	a.goal.mu.Lock()
	if a.goal.goal != nil {
		a.goal.goal.stalls = 0
	}
	a.goal.mu.Unlock()
}

// goalRefreshTokens recomputes TokensUsed from the session usage delta.
func (a *Agent) goalRefreshTokens(base int64) {
	total := int64(a.usage.snapshot().TotalTokens)
	a.goal.mu.Lock()
	if a.goal.goal != nil {
		used := max(total-base, 0)
		a.goal.goal.TokensUsed = used
	}
	a.goal.mu.Unlock()
}

func (m *goalManager) setPending(value any, innerThread string, turns, prefix int) {
	m.mu.Lock()
	m.pendingValue = value
	m.innerThread = innerThread
	m.pendingTurns = turns
	m.pendingPrefix = prefix
	m.mu.Unlock()
}

// goalVerdict is the evaluator's structured output.
// Goal-verdict tokens shared by the evaluate prompt, the state machine and
// the response parser. They appear verbatim in the model prompt, so changing
// a value means changing the prompt text too.
const (
	verdictComplete = "complete"
	verdictContinue = "continue"
	verdictBlocked  = "blocked"
)
