package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/engine/tracing"
)

// SettingsSource reads the effective settings snapshot at invoke time
// (the serve composition passes its settingsstore.Store).
type SettingsSource interface {
	Load() settings.Settings
}

// Handles is the workflow plane's late-bound runtime: the tool registers
// before the agent exists (ExtraTools are assembly-time), and the
// composition binds the built handles right after assembly.
type Handles struct {
	mu      sync.Mutex
	invoke  Invoker
	exec    executor.Executor
	src     SettingsSource
	journal Journal
	workdir string
}

// NewHandles returns unbound handles.
func NewHandles() *Handles { return &Handles{} }

// Bind attaches the assembled runtime: the agent-plane invoker, the
// process executor, the live settings source, the persistence journal,
// and the working directory commands resolve against.
func (h *Handles) Bind(invoke Invoker, exec executor.Executor, src SettingsSource, journal Journal, workdir string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invoke, h.exec, h.src, h.journal, h.workdir = invoke, exec, src, journal, workdir
}

// snapshot reads the bound runtime; unbound handles are an assembly bug.
func (h *Handles) snapshot() (Invoker, executor.Executor, settings.Settings, Journal, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.invoke == nil {
		return nil, nil, settings.Settings{}, nil, "", fmt.Errorf("workflow: handles not bound (assembly bug)")
	}
	db := settings.Default()
	if h.src != nil {
		db = h.src.Load()
	}
	return h.invoke, h.exec, db, h.journal, h.workdir, nil
}

// RunTool returns the WorkflowRun tool: submit one declarative graph and
// run it to settlement inside this call. Registered in the main agent's
// toolset only (workflow tasks run as derived conversations; there is no
// nesting).
func RunTool(h *Handles) coretools.Tool {
	type runArgs struct {
		// Graph is the workflow graph as JSON (see the tool description).
		Graph string `json:"graph"`
	}
	t, err := coretools.FromFunc("WorkflowRun", workflowRunDescription, func(ctx context.Context, a runArgs) (coretools.Result, error) {
		invoke, exec, db, journal, workdir, err := h.snapshot()
		if err != nil {
			return coretools.Result{Content: "Error: " + err.Error()}, nil
		}
		var g Graph
		if err := json.Unmarshal([]byte(a.Graph), &g); err != nil {
			return coretools.Result{Content: fmt.Sprintf("Error: graph JSON does not parse: %v", err)}, nil
		}
		runID := "wf-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		// The live card surface: fold the run's events into the session's
		// snapshot (the serve endpoint reads the same registry). A bare
		// invocation outside a server-driven run has no session scope and
		// simply does not feed the card.
		statuses := ActiveStatuses()
		sessionID := ""
		if sc, ok := tracing.RunFrom(ctx); ok {
			sessionID = sc.SessionID
		}
		res, runErr := Run(ctx, g, Options{
			Task: AgentTasks{
				Invoke: invoke,
				RunID:  runID,
				CallID: agent.CallIDFrom(ctx),
			}.Task,
			Command:    ExecCommands(exec, workdir),
			Journal:    journal,
			MaxAgents:  db.WorkflowsMaxAgents,
			QueueDepth: db.WorkflowsQueueDepth,
			OnEvent: func(ev Event) {
				ev.RunID = runID
				statuses.Fold(sessionID, ev)
			},
		})
		if runErr != nil {
			return coretools.Result{Content: "Error: " + runErr.Error()}, nil
		}
		if res.Report != "" {
			return coretools.Result{Content: res.Report}, nil
		}
		// Without a report node, hand back the node results compactly.
		var b strings.Builder
		fmt.Fprintf(&b, "workflow %q settled; node results:", g.Name)
		for _, n := range g.Nodes {
			v, ok := res.Nodes[n.ID]
			if !ok {
				continue
			}
			raw, _ := json.Marshal(v)
			fmt.Fprintf(&b, "\n%s: %s", n.ID, raw)
		}
		return coretools.Result{Content: b.String()}, nil
	})
	return tools.MustTool(t, err)
}

const workflowRunDescription = `Run a dynamic workflow: a declarative graph of parallel subagent tasks,
deterministic command gates, and a final report — orchestration that runs without
spending this conversation's context.

Only call this when the user explicitly asks for a workflow (they name "workflow"
or "工作流"); a single delegation belongs to the Task tool instead.

The graph is JSON with three node types and three edge types:

Nodes (unique id each):
- {"id":"survey","type":"task","agent":{"name":"surveyor","persona":"..."},
   "prompt":"list the changed files","schema":{"fields":{"files":{"type":"array"}}}}
  One task = one derived agent conversation. Tasks sharing an agent name share one
  conversation (the same judge stays consistent); prompt and agent name may
  reference {{item}} on fan-out. "schema" validates the answer's fields
  (string|number|boolean|enum|array); answers come back as JSON objects.
- {"id":"test","type":"command","command":{"cmd":"make","args":["test"],"timeout_ms":60000}}
  A deterministic check the harness itself runs (fixed argv, no shell); the exit
  code is a value you branch on. The user approves the whole command set up front.
- {"id":"out","type":"report","text":"{{survey}} found: {{review}}"}
  The final handoff, templated from prior results ({{node}} and {{node.field}}).
  At most one report node, always last.

Edges:
- {"from":"a","to":"b"}                      sequence: b runs once a settles
- {"from":"a","to":"b","type":"fan","over":"files"}
  Fan-out: one b instance per item of a's result list ({{item}} binds per item).
  The item count is data-decided: how many files the survey returns is how many
  reviewers run. The fan edge is the target's only incoming edge.
- {"from":"a","to":"b","type":"cond","when":{"path":"exitCode","op":"ne","value":0}}
  Branch: b runs only when the predicate holds on a's result (ops: eq, ne, in,
  exists, gte, lte, empty). A cond edge pointing backwards is a bounded loop:
  {"from":"critique","to":"draft","type":"cond","when":{"path":"approved","op":"eq",
  "value":false},"max_rounds":3} re-runs the body until approved or the bound.

Sizing: a fresh task per unit of work; fan out over what an earlier task returns;
gate loops on commands where a command can decide. Task counts are capped by the
server's workflow settings (over-cap tasks queue; a queue deeper than the setting
fails the run rather than trimming).`

var (
	_ Invoker        = (func(ctx context.Context, h []messages.Message, t string) ([]messages.Message, error))(nil)
	_ SettingsSource = settings.None{}
)

// ObjectivePrompt shapes a /workflow invocation into the binding trigger
// the WorkflowRun contract requires: the user named workflow as the means,
// so the routing question is closed.
func ObjectivePrompt(objective string) string {
	return objective + "\n\n(The user explicitly requested a workflow for this: author one WorkflowRun graph for the objective and run it.)"
}
