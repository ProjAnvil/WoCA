// tasktools.go is the Task tool family — delegation to subagents: the
// tool declarations, argument decoding, the fork/send classification
// and the subagent execution loop (TaskOutput/TaskStop included). The
// runtime the tools drive lives in taskmanager.go.
package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/tools"
)

const taskDescription = `Launch a subagent to handle a self-contained piece of work and return a concise report. Set run_in_background to run it asynchronously (poll with TaskOutput, stop with TaskStop). Set fork=true to copy the current conversation into the subagent first — it starts with your full context instead of a blank slate, which fits "continue this thread in parallel" tasks.`

type taskArgs struct {
	Description     string `json:"description"`
	Prompt          string `json:"prompt"`
	SubagentType    string `json:"subagent_type,omitempty"`
	RunInBackground bool   `json:"run_in_background,omitempty"`
	Fork            bool   `json:"fork,omitempty"`
}

const taskOutputDescription = `Fetch the current output and status of a background task launched with the Task tool. Set wait_ms to block inside this call until the task finishes or the wait elapses (max 600000ms), instead of polling repeatedly.`

type taskOutputArgs struct {
	TaskID string `json:"task_id"`
	WaitMS int    `json:"wait_ms,omitempty"`
}

const taskStopDescription = `Stop a running background task launched with the Task tool.`

type taskStopArgs struct {
	TaskID string `json:"task_id"`
}

// childErrorChannel carries a subagent child's terminal model error (the
// child model guard records it; see subagents.go). The background driver
// surfaces it as the run's error, while the fan-out path's report backfill
// already carries the "Error: ..." text.
const childErrorChannel = "child_error"

// taskTools builds the Task / TaskOutput / TaskStop tools, wired to the agent's
// subagent runner and task manager.
func (a *Agent) taskTools() []coretools.Tool {
	task := tools.MustTool(coretools.FromFunc("Task", taskDescription, a.runTask))
	taskOutput := tools.MustTool(coretools.FromFunc("TaskOutput", taskOutputDescription, a.taskOutput))
	taskStop := tools.MustTool(coretools.FromFunc("TaskStop", taskStopDescription, a.taskStop))
	return []coretools.Tool{task, taskOutput, taskStop}
}

func (a *Agent) runTask(ctx context.Context, args taskArgs) (coretools.Result, error) {
	if args.Description == "" && args.Prompt == "" {
		return coretools.Result{}, fmt.Errorf("task requires a description or prompt")
	}
	prompt := args.Prompt
	if prompt == "" {
		prompt = args.Description
	}

	var def *agents.Definition
	if args.SubagentType != "" {
		d, ok := agents.Find(a.agentsFor(ctx), args.SubagentType)
		if !ok {
			return coretools.Result{}, fmt.Errorf("unknown subagent_type %q", args.SubagentType)
		}
		def = &d
	}
	name := subagentName(def, args)
	// SubagentStart fires once the task is validated and named, ahead of the
	// background run (the fan-out path fires it at the child's first node).
	// Its feedback is informational.
	_, _ = a.runSubagentStart(ctx, name)

	history := []messages.Message{messages.Human(prompt)}
	if args.Fork {
		// Subagent fork: the subagent inherits the parent's live transcript
		// and continues with the task at hand. The inherited turns get the
		// parent's compaction check: the parent may have grown past the
		// limit within its run.
		base, _ := forkBase(a.transcriptSnapshot())
		history = append(a.CompactHistory(ctx, base), messages.Human(forkTaskPrompt(prompt)))
	}

	if args.RunInBackground {
		t, err := a.tasks.start(ctx, args.Description, prompt, name)
		if err != nil {
			return coretools.Result{}, err
		}
		// D3: the background subagent detaches from the tool call's
		// cancellation — a run stop or approval timeout no longer kills it —
		// while keeping the ctx values it was launched with (run workspace,
		// run executor, run scope). The cancel handle belongs to TaskStop /
		// the user stop alone, exactly like a background shell.
		runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		t.setCancel(cancel)
		go func() {
			// exited releases StopAll's settle once this goroutine — and the
			// subagent run it drives — has fully returned.
			defer close(t.exited)
			report, err := a.runSubagent(runCtx, history, func(text string) { t.appendOutput(text) }, def)
			// Honest status per the shared vocabulary: a subagent error is a
			// failed task, not a completed one with an "Error:" body.
			status := TaskCompleted
			if err != nil {
				status = TaskFailed
				report = "Error: " + err.Error()
			}
			// SubagentStop fires once the subagent run is over (report or
			// error alike — both leave a final report; completed, failed or
			// stopped alike). It runs on a detached copy of runCtx —
			// TaskStop's cancellation is exactly what ended the subagent
			// run, and the command runner fails on a cancelled context, so a
			// stopped task would otherwise skip the hook (same reasoning as
			// recordTaskEvent below). It runs BEFORE the final state lands
			// so the exit-2 feedback reaches every report consumer:
			// TaskOutput, the completion notification and the L1 episode.
			report = a.withSubagentStopFeedback(context.WithoutCancel(runCtx), name, report)
			t.setFinalIfRunning(status, report)
			// Completion notification for the starting run's session. It
			// fires for stopped tasks too — completion() then renders the
			// stopped status line, attributed when the user stopped it — so
			// TaskStop never silently drops a task.
			a.tasks.notifyDone(t)
			// L1 episode for the completed subagent task. runCtx may already
			// be cancelled by TaskStop, but its values (run workspace) are
			// still readable; the write itself is detached.
			a.recordTaskEvent(runCtx, name, args.Description, report, err)
		}()
		return coretools.Result{Content: fmt.Sprintf("Started background task %s: %s", t.ID, args.Description)}, nil
	}

	// Foreground Task calls never execute here: route2 fans them out as
	// subgraph Sends (design §3.2) and rejected ones arrive at the tools node
	// as override decisions. Reaching this arm means the routing table and
	// the graph topology disagreed — fail loudly rather than silently
	// running a child outside the fan-out machinery.
	return coretools.Result{}, fmt.Errorf("foreground Task %q was routed to the tools node instead of the subagent fan-out; report this as a bug", name)
}

// forkBase splits a transcript snapshot into what a fork inherits: the
// turns, and the parent's system prompt that heads the snapshot ("" when
// there is none). A compaction summary right behind the prompt is
// transcript, not prompt — it stays, or the fork would lose every turn the
// parent only knows through it.
func forkBase(snapshot []messages.Message) (turns []messages.Message, systemPrompt string) {
	if len(snapshot) > 0 && snapshot[0].Role == messages.RoleSystem && !compact.IsSummary(snapshot[0]) {
		return snapshot[1:], snapshot[0].Content
	}
	return snapshot, ""
}

// classifyTaskCall is the fan-out's admission check for one already-allowed
// Task call (design §3.2), shared by the approval node's decision pass. It
// returns either a Send (node + child initial state) or a rejection override
// result; (nil, nil) means the call is none of the fan-out's business (not a
// Task, background, or already decided). admitted is the running admission
// count (active children plus this batch's earlier admissions) — reject
// mode refuses at the cap; queue mode defers to the child-node slot gate.
func (a *Agent) classifyTaskCall(ctx context.Context, call messages.ToolCall, admitted *int) (*lgtypes.Send, *coretools.Result) {
	if call.Name != "Task" {
		return nil, nil
	}
	var args taskArgs
	if err := decodeArgs(call.Args, &args); err != nil {
		return nil, &coretools.Result{Content: "Error: " + err.Error()}
	}
	if args.Description == "" && args.Prompt == "" {
		return nil, &coretools.Result{Content: "Error: task requires a description or prompt"}
	}
	if args.RunInBackground {
		return nil, nil // background Tasks execute through the tools node
	}
	def := generalSubagentDef
	if args.SubagentType != "" {
		d, ok := agents.Find(a.agentsFor(ctx), args.SubagentType)
		if !ok {
			return nil, &coretools.Result{Content: fmt.Sprintf("Error: unknown subagent_type %q", args.SubagentType)}
		}
		def = d
	}
	node := subagentNodeName(def)
	child := a.childForNode(node)
	if child == nil {
		return nil, &coretools.Result{Content: fmt.Sprintf("Error: subagent %q could not be registered in this run's graph (its definition changed mid-run); retry in a new turn", def.Name)}
	}
	// D12 admission: reject mode keeps the decision-pass check (the cap
	// rejects with a reason); queue mode defers the gate to the child node
	// (subagentRuns.waitForSlot), so the batch still dispatches and the
	// over-cap children hold at their node entry until a slot frees.
	if admitted != nil && !a.subagents.queueMode() {
		if *admitted >= a.subagents.capLimit() {
			return nil, &coretools.Result{Content: fmt.Sprintf("Error: subagent concurrency limit reached (%d); retry later or run in background", a.subagents.capLimit())}
		}
		*admitted++
	}
	return &lgtypes.Send{Node: node, Arg: a.sendArgs(ctx, child, call)}, nil
}

// sendArgs builds the child graph's initial state (the Send arg, design
// §3.2): the child's system prompt plus the prompt history (or the forked
// transcript), and the subagent meta on its own state channel. Unknown keys
// on the child side fall back to LastValue, but the child registers the
// subagent channel explicitly so durable checkpoints round-trip the meta.
func (a *Agent) sendArgs(ctx context.Context, child *Agent, call messages.ToolCall) map[string]any {
	var args taskArgs
	_ = decodeArgs(call.Args, &args) // validated by classifyTaskCall
	prompt := args.Prompt
	if prompt == "" {
		prompt = args.Description
	}
	var def *agents.Definition
	if args.SubagentType != "" {
		if d, ok := agents.Find(a.agentsFor(ctx), args.SubagentType); ok {
			def = &d
		}
	}
	name := subagentName(def, args)
	history := []messages.Message{messages.Human(prompt)}
	// Fork-mode system prompt (deepagents 0.7.35 borrow): keep the PARENT's
	// system message instead of the child's subagent prompt — the fork is a
	// continuation of this thread, and a shared prefix lets the provider
	// reuse the parent's prompt cache across both conversations.
	forkSystem := ""
	if args.Fork {
		base, system := forkBase(a.transcriptSnapshot())
		forkSystem = system
		base = a.CompactHistory(ctx, base)
		history = append(append([]messages.Message(nil), base...), messages.Human(forkTaskPrompt(prompt)))
	}
	meta := subagentMeta{
		Def:          name,
		ParentCallID: call.ID,
		Session:      sessionFromCtx(ctx),
		Origin:       "subagent:" + name + "#" + call.ID,
		Description:  args.Description,
	}
	if forkSystem != "" {
		msgs := append([]messages.Message{messages.System(forkSystem)}, history...)
		return map[string]any{
			"messages":          msgs,
			subagentChannelName: meta,
		}
	}
	msgs := append([]messages.Message{messages.System(child.systemPrompt)}, history...)
	return map[string]any{
		"messages":          msgs,
		subagentChannelName: meta,
	}
}

// withSubagentStopFeedback fires the SubagentStop hooks for a finished
// subagent and appends exit-2 feedback to its report inside the documented
// wrapper. There is no re-run loop (a divergence from Claude Code's
// continue-the-subagent semantics): the blocked flag is informational and
// only the feedback travels, into the report.
func (a *Agent) withSubagentStopFeedback(ctx context.Context, name, report string) string {
	feedback, blocked := a.runSubagentStop(ctx, name)
	if blocked && feedback != "" {
		return report + "\n<subagent-stop-feedback>\n" + feedback + "\n</subagent-stop-feedback>"
	}
	return report
}

// subagentName resolves the display name for task events.
func subagentName(def *agents.Definition, args taskArgs) string {
	if def != nil && def.Name != "" {
		return def.Name
	}
	if args.SubagentType != "" {
		return args.SubagentType
	}
	return "general"
}

// forkTaskPrompt wraps the fork directive so the subagent knows it inherited
// the conversation above.
func forkTaskPrompt(prompt string) string {
	return "<task-fork>\nYou are a fork of the conversation above and inherit its full context. Complete the following task yourself:\n" + prompt + "\n</task-fork>"
}

func (a *Agent) taskOutput(ctx context.Context, args taskOutputArgs) (coretools.Result, error) {
	session := sessionFromCtx(ctx)
	t, err := a.tasks.lookup(session, args.TaskID)
	if err != nil {
		// The listing carries only the tasks this session can see, and the
		// message names no task id at all — a foreign id must stay
		// indistinguishable from a nonexistent one.
		return coretools.Result{}, fmt.Errorf("no background task (started tasks: %s)", formatTaskIDs(a.tasks.ListFor(session)))
	}
	if args.WaitMS > 0 {
		// Block until the task reaches a terminal state, the (clamped) wait
		// elapses, or the surrounding tool call is cancelled. NewTimer over
		// time.After so an early return stops the timer instead of letting it
		// fire for the full wait (up to MaxWaitMS) after the caller moved on.
		wait := time.Duration(min(args.WaitMS, tools.MaxWaitMS)) * time.Millisecond
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-t.done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	status, output, final := t.snapshot()
	switch status {
	case TaskRunning:
		if output == "" {
			return coretools.Result{Content: fmt.Sprintf("Task %s is still running (no output yet).", t.ID)}, nil
		}
		return coretools.Result{Content: fmt.Sprintf("Task %s is still running. Output so far:\n%s", t.ID, output)}, nil
	case TaskStopped:
		return coretools.Result{Content: fmt.Sprintf("Task %s was stopped.", t.ID)}, nil
	default:
		return coretools.Result{Content: final}, nil
	}
}

func (a *Agent) taskStop(ctx context.Context, args taskStopArgs) (coretools.Result, error) {
	session := sessionFromCtx(ctx)
	info, alreadyFinished, err := a.tasks.StopFor(session, args.TaskID, tools.StopByModel)
	if err != nil {
		return coretools.Result{}, fmt.Errorf("no background task (started tasks: %s)", formatTaskIDs(a.tasks.ListFor(session)))
	}
	if alreadyFinished {
		return coretools.Result{Content: fmt.Sprintf("Task %s already finished (%s).", info.ID, info.Status)}, nil
	}
	return coretools.Result{Content: fmt.Sprintf("Stopped task %s.", info.ID)}, nil
}

// formatTaskIDs renders a task id listing for not-found errors, mirroring
// formatShellIDs: only ids the caller can already see ever appear.
func formatTaskIDs(list []BackgroundTaskInfo) string {
	if len(list) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(list))
	for _, info := range list {
		ids = append(ids, info.ID)
	}
	return strings.Join(ids, ", ")
}

// runSubagent runs a subagent to completion from the given history. If onText
// is non-nil it streams model text into the callback (used for background
// task output). Returns the subagent's final assistant text.
func (a *Agent) runSubagent(ctx context.Context, history []messages.Message, onText func(string), def *agents.Definition) (string, error) {
	sub, err := a.newSubagent(ctx, def)
	if err != nil {
		return "", err
	}
	if onText == nil {
		msgs, err := sub.Invoke(ctx, history, NewThreadID())
		if err != nil {
			return "", err
		}
		if em := childErrorOf(msgs); em != "" {
			return "", errors.New(em)
		}
		return lastAIText(msgs), nil
	}

	// Streaming subagent run (background Task output): consume node
	// updates for complete AI messages and the final values snapshot.
	// The child runs on its own goroutine, so it must not see the parent
	// run's execution-meta carrier (see detachRunMetaCtx).
	ctx = detachRunMetaCtx{ctx}
	// The child is its own invocation for the run-scoped middleware hooks
	// (fork parity: every agent graph carries before/after_agent): a fresh
	// scope keyed by the child, so the parent's once-flags do not suppress
	// the child's hooks (the non-streaming twin gets this via sub.Invoke).
	ctx = sub.beginRunHooks(ctx)
	childState, err := sub.applyBeforeAgent(ctx, sub.NewState(ctx, history))
	if err != nil {
		return "", err
	}
	final := ""
	childErr := ""
	for chunk, err := range sub.afterAgentStream(ctx, sub.Graph().Stream(ctx, childState, lggraph.StreamOptions{
		Options: lggraph.Options{ThreadID: NewThreadID()},
		Modes:   []lggraph.StreamMode{lggraph.StreamUpdates, lggraph.StreamValues},
	})) {
		if err != nil {
			return "", err
		}
		switch chunk.Mode {
		case lggraph.StreamUpdates:
			updates, _ := chunk.Payload.(map[string]any)
			if intrs, ok := updates[lgcheckpoint.ReservedInterrupt].([]lgtypes.Interrupt); ok && len(intrs) > 0 {
				// A background subagent has no one to answer a pause: fail
				// the task closed instead of completing with a silent empty
				// report. (Foreground children pause the parent natively:
				// their interrupts bubble through the subgraph node.)
				if req, ok := decodeInterruptPayload(intrs[0].Value).(PermissionRequest); ok && req.ToolName != "" {
					return "", fmt.Errorf("subagent paused for a permission (%s) it cannot ask while running in the background", req.ToolName)
				}
				return "", fmt.Errorf("subagent paused (%v) while running in the background with no one to answer", decodeInterruptPayload(intrs[0].Value))
			}
			for _, v := range updates {
				nodeUpdate, _ := v.(map[string]any)
				for _, m := range MessagesFrom(nodeUpdate) {
					if m.Role != messages.RoleAI {
						continue
					}
					if text := strings.TrimSpace(m.Content); text != "" {
						onText(text)
					}
					for _, tc := range m.ToolCalls {
						onText(fmt.Sprintf("  %s(%v)", tc.Name, tc.Args))
					}
				}
			}
		case lggraph.StreamValues:
			st := valuesState(chunk.Payload)
			final = lastAIText(MessagesFrom(st))
			if em, _ := st[childErrorChannel].(string); em != "" {
				childErr = em
			}
		}
	}
	if childErr != "" {
		return "", errors.New(childErr)
	}
	return final, nil
}

func valuesState(payload any) map[string]any {
	state, _ := payload.(map[string]any)
	return state
}

// childErrorOf extracts a child's terminal model error from a final message
// list (the Invoke path's flag read; the channel value rides the state, and
// the error text is already the last AI message).
func childErrorOf(msgs []messages.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == messages.RoleAI {
			if rest, ok := strings.CutPrefix(msgs[i].Content, "Error: "); ok && rest != "" {
				return msgs[i].Content
			}
			return ""
		}
	}
	return ""
}

// NewThreadID mints a fresh checkpoint thread identifier.
func NewThreadID() string {
	return "run-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func lastAIText(msgs []messages.Message) string {
	for _, msg := range slices.Backward(msgs) {
		if msg.Role == messages.RoleAI && msg.Content != "" {
			return msg.Content
		}
	}
	return ""
}
