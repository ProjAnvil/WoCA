// Package agent builds the woca coding agent as an explicit langgraph
// graph: a model node bound to the tool set, a tools node that executes tool
// calls (with a permission gate and user-interaction interrupts), and a
// conditional edge that loops back through the tools until the model stops
// requesting them. It also provides plan mode and Task-spawned subagents.
// The graph runtime itself is the langchain-golang langgraph package; this
// file only wires woca's nodes, reducers, and interrupt payloads into it.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	lgruntime "github.com/projanvil/langchain-golang/langgraph/runtime"
	lgtypes "github.com/projanvil/langchain-golang/langgraph/types"
	"golang.org/x/sync/singleflight"

	"github.com/projanvil/woca/engine/agent/activity"
	"github.com/projanvil/woca/engine/agent/queue"
	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/bus"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/cpserde"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/model"
	"github.com/projanvil/woca/engine/obslog"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/prompt"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
)

const (
	nodeModel = "model"
	nodeTools = "tools"
)

// Interrupt payloads and resume answers are woca structs; registering them
// with lgcp lets the durable checkpoint savers round-trip them (the fork's
// serde registry covers only langchain core types). Names are persisted —
// stable across releases.
func init() {
	cpserde.RegisterType(PermissionRequest{}, "woca.agent.PermissionRequest")
	cpserde.RegisterType(AskUserRequest{}, "woca.agent.AskUserRequest")
	cpserde.RegisterType(AskUserAnswer{}, "woca.agent.AskUserAnswer")
	cpserde.RegisterType(PlanApprovalRequest{}, "woca.agent.PlanApprovalRequest")
	cpserde.RegisterType(ApprovalRequest{}, "woca.agent.ApprovalRequest")
	cpserde.RegisterType(ApprovalAnswer{}, "woca.agent.ApprovalAnswer")
	cpserde.RegisterType(decisionsState{}, "woca.agent.decisions")
	cpserde.RegisterType(subagentMeta{}, "woca.agent.subagentMeta")
	cpserde.RegisterType(GoalDelta{}, "woca.agent.GoalDelta")
	cpserde.RegisterType(ReasoningDelta{}, "woca.agent.ReasoningDelta")
}

// MessagesReducer implements langgraph's add_messages semantics: append a
// batch of messages, replacing any existing message with the same ID.
func MessagesReducer(existing, update any) any {
	var base []messages.Message
	if existing != nil {
		base, _ = existing.([]messages.Message)
	}
	add, _ := update.([]messages.Message)

	byID := map[string]int{}
	for i, m := range base {
		if m.ID != "" {
			byID[m.ID] = i
		}
	}
	out := append([]messages.Message(nil), base...)
	for _, m := range add {
		if m.ID != "" {
			if idx, ok := byID[m.ID]; ok {
				out[idx] = m
				continue
			}
			byID[m.ID] = len(out)
		}
		out = append(out, m)
	}
	return out
}

// MessagesFrom extracts the message slice from a graph state.
func MessagesFrom(state map[string]any) []messages.Message {
	if state == nil {
		return nil
	}
	msgs, _ := state["messages"].([]messages.Message)
	return msgs
}

// messagesChannel adapts MessagesReducer to the fork channels.Reducer shape
// (identical semantics; the fork's error return is always nil here).
func messagesChannel(existing, update any) (any, error) {
	return MessagesReducer(existing, update), nil
}

// PermissionRequest is surfaced when a tool needs approval.
type PermissionRequest struct {
	ToolName   string         `json:"tool_name"`
	ToolArgs   map[string]any `json:"tool_args"`
	Reason     string         `json:"reason"`
	IsReadOnly bool           `json:"is_read_only"`
}

// AskUserRequest is surfaced by the AskUserQuestion tool.
type AskUserRequest struct {
	Questions []tools.Question `json:"questions"`
}

// AskUserAnswer is the resume value for AskUserRequest: one answer per question.
type AskUserAnswer struct {
	Answers []string `json:"answers"`
}

// PlanApprovalRequest is surfaced by ExitPlanMode.
type PlanApprovalRequest struct {
	Plan string `json:"plan"`
}

// SubagentInterrupt wraps a foreground Task subagent's permission pause so
// the parent graph surfaces it for approval — the interrupt-relay envelope
// the 2026-09-12 design shipped. Task 7 replaced the relay with the Send
// fan-out; this type survives ONLY so drivers can decode pre-upgrade paused
// checkpoints, and resuming such a thread takes the interrupted-marker path
// (the Task 5 legacy guard) rather than re-running the relay.
type SubagentInterrupt struct {
	Subagent   string            `json:"subagent"`
	ToolCallID string            `json:"tool_call_id"`
	ThreadID   string            `json:"thread_id"`
	Inner      PermissionRequest `json:"inner"`
	Seq        int               `json:"seq,omitempty"`
}

// Config configures an Agent.
type Config struct {
	Model    language.ChatModel
	Registry *tools.Registry
	// ToolFilter, when set, drops root-agent tools whose names it rejects
	// — the host-plane composition seam (spec 2026-12-09 §1). It applies to
	// the whole assembled surface (registry base + agent-built families +
	// extras); nil keeps everything. Subagents are never filtered.
	ToolFilter func(name string) bool
	// Exec is the execution backend subagents build their tool registries
	// on, so spawned subagents inherit the parent's executor (local or
	// sandboxed). Nil falls back to the local machine.
	Exec           executor.Executor
	SystemPrompt   string
	PermissionMode config.PermissionMode
	RecursionLimit int
	WorkDir        string
	// SystemPromptFor, when set, builds the system prompt for every run from
	// its workspace and the active model name (serve-mode sessions in other
	// projects need the environment section, git status and project memory
	// files to name the session's directory; the model name appears in the
	// prompt and must track SetModel). Results are cached per
	// workspace+model. Nil keeps SystemPrompt for every run.
	SystemPromptFor func(workDir, model string) string
	// SystemPromptForCtx, when set, WINS over SystemPromptFor and carries
	// the run's context plus the turn ordinal (WithPromptTurn) — the host
	// prompt seam (engine's SystemPrompt.ForTurn). Results are NOT cached:
	// the host owns prompt mutability. Nil keeps the SystemPromptFor path.
	SystemPromptForCtx func(ctx context.Context, workDir, model string) string
	// SkillsFor, when set, resolves the skill set for a run's workspace
	// (project-level .woca/skills and .claude/skills must follow the session
	// workspace). Nil keeps Skills.
	SkillsFor func(workdir string) []skills.Skill
	// AgentsFor, when set, resolves custom subagent definitions for a run's
	// workspace. Nil keeps Agents.
	AgentsFor func(workdir string) []agents.Definition
	// HooksFor, when set, builds the hook runner for a run's workspace
	// (project-level hooks config and the hooks' cwd follow the session
	// workspace). Nil keeps Hooks.
	HooksFor func(workdir string) *hooks.Runner
	// Subagent marks this agent as a Task-spawned subagent: it excludes the
	// Task/AskUserQuestion/plan-mode tools.
	Subagent bool
	// SubagentModel optionally overrides the model used by Task-spawned
	// subagents (defaults to Model).
	SubagentModel language.ChatModel
	// Hooks optionally runs PreToolUse/PostToolUse/Stop hooks around tool calls.
	Hooks *hooks.Runner
	// StopGates are Go stop validators (spec 2026-12-09 §6.5): "" lets the
	// run end, a reason blocks and feeds back. Run after the shell Stop
	// hooks.
	StopGates []StopGateFunc
	// CompactInjectors inject context at compaction time (the PreCompact
	// Go twin).
	CompactInjectors []CompactInjectFunc
	// ToolGuards are in-process tool gates (the embedding host's plugin
	// surface). They run after the permission gate, before execution; deny
	// skips the call, ask escalates to the permission prompt. Installing
	// any guard disables speculative tool execution.
	ToolGuards []ToolGuard
	// ModelHooks are in-process model-round transformers (the embedding
	// host's plugin surface): request-scoped context injection or reply
	// short-circuit before the call, reply replacement after it (the model
	// node buffers its stream while hooks are installed). Empty keeps the
	// node byte-identical to the un-instrumented path.
	ModelHooks []ModelHook
	// ModelWrappers wrap the chat model itself at assembly time and on
	// every tool rebind (the call-level extension point: caching, retries,
	// fan-out). Observation stays outermost. Empty keeps the stack as-is.
	ModelWrappers []ModelWrapper
	// ResponseObservers are in-process response observers — PostSampling's
	// Go twin (observers.go). Fired asynchronously after each completed
	// model response; inherited by subagents. Empty keeps the model node
	// byte-identical to the un-instrumented path.
	ResponseObservers []ResponseObserver
	// SubagentObservers are in-process subagent lifecycle observers — the
	// SubagentStart/SubagentStop Go twin (observers.go). Fired alongside
	// the shell hooks at the same emission points; inherited by subagents.
	SubagentObservers []SubagentLifecycleObserver
	// NotificationObservers are in-process notification observers — the
	// Notification Go twin (observers.go). Fired right after the shell
	// hook, immediately before permission interrupts; inherited by
	// subagents.
	NotificationObservers []NotificationObserver
	// Middlewares are the agent-middleware plane (the fork's
	// langchain/agents vocabulary: WrapModelCall/WrapToolCall wrap the
	// model and tool calls inside the woca graph's own nodes;
	// StateSchemaContributor and ToolProvider contribute at assembly).
	// Registration order is execution order for the outermost wrap. The
	// whole stack is inherited by subagents. Middlewares implementing none
	// of the supported hooks are dropped at construction.
	Middlewares []any
	// Skills are loaded skills exposed via the Skill tool.
	Skills []skills.Skill
	// ExtraTools are appended to the tool set (e.g. MCP tools).
	ExtraTools []coretools.Tool
	// CompactThreshold enables auto-compaction above this token estimate
	// (0 disables). AutoCompactThreshold derives the limit from the live
	// model's context window instead, so it follows every model switch.
	CompactThreshold int
	// Summarizer is the model used to summarize during auto-compaction.
	Summarizer language.ChatModel
	// SummarizerFollowsModel binds the summarizer to the live chat model:
	// every SetModel swap replaces it, so a model switch never leaves
	// summarization on the previous provider and its credentials.
	SummarizerFollowsModel bool
	// Bus, when set, enables the SendMessage tool (team coordination).
	Bus *bus.Bus
	// Permissions are explicit allow/deny/ask rules, checked before the mode.
	Permissions *permissions.Rules
	// FallbackModel, when set, is used by a model.Router after retries fail.
	FallbackModel language.ChatModel
	// ModelMaxRetries configures transient-error retries (0 = default 2).
	ModelMaxRetries int
	// Agents are custom subagent definitions for the Task tool.
	Agents []agents.Definition
	// CheckpointDir, when set, persists graph checkpoints for cross-process
	// interrupt/resume (file backend).
	CheckpointDir string
	// Checkpointer, when set, is used directly as the graph checkpointer
	// (e.g. the sqlite/postgres backend selected in settings). It takes
	// precedence over CheckpointDir. Type is the fork langgraph Saver.
	Checkpointer lgcheckpoint.Saver
	// MaxTokensEscalator, when set, rebuilds the chat model with a higher
	// output-token cap for the escalation path of max-output-tokens recovery
	// (the 8k→64k retry). Wire it only when the user did not set an explicit
	// cap; nil disables escalation and recovery goes straight to the
	// continuation-message path.
	MaxTokensEscalator func() (language.ChatModel, error)
	// ToolResultBudgetChars is the aggregate character budget per tool round
	// applied when assembling model requests (0 = the 200k default; negative
	// disables).
	ToolResultBudgetChars int
	// EmitToolUseSummaries generates short human-readable labels for each
	// completed tool batch asynchronously (UI-only, never enters the model
	// context). Requires Summarizer; skipped for subagents. Wire it for
	// interactive sessions only (the mobile-display gate).
	EmitToolUseSummaries bool
	// RefreshTools, when set, re-collects the extra (non-registry) tools
	// between turns: a changed set rebinds the
	// model so newly available tools (e.g. hot-added MCP tools) are usable
	// in the next round.
	RefreshTools func(ctx context.Context) []coretools.Tool
	// MemoryEngine is the memory engine. When set, the per-turn prefetch
	// runs semantic Recall and attaches the hits as memory attachments.
	// Nil disables the subsystem.
	MemoryEngine memory.Engine
	// LoadSettings re-reads persisted settings per run (nil-safe to omit in
	// tests); the memory paths read ladym-topk / ladym-autoretain /
	// ladym-system2 live.
	LoadSettings func() settings.Settings
	// MaxTurns caps the model rounds within one turn; 0 is unlimited.
	// Reaching the cap ends the turn with a
	// <max-turns-reached> marker.
	MaxTurns int
	// BashPolicy, when non-empty, gates Bash commands (allow/deny).
	BashPolicy tools.CommandPolicy
	// McpAuth, when set, runs the OAuth flow for an MCP server (the McpAuth
	// tool); nil omits the tool.
	McpAuth func(ctx context.Context, server string) error
	// Obs is the observability log (graph/state/session/message tracing).
	// Nil disables recording; the store's own enabled flag gates every write.
	Obs *obslog.Store
	// PolicySource, when set, stores per-session permission policy (mode,
	// plan flag, grants): serve-mode sessions run concurrently over one
	// agent, and each run addresses its session's entry through the ctx
	// carrier (WithSessionPolicy). Nil keeps the agent-global mode/planMode
	// fields — the single-session behavior of the TUI, CLI and tests.
	PolicySource SessionPolicySource
	// MaxConcurrentSubagents caps the concurrently active foreground
	// subagent children per session (graph-native HITL D12). It is the
	// subagents.max-concurrent settings value injected at assembly
	// (internal/agentbuild reads the settings store; enterprise bridges
	// receive it through the config pack's managed overlay). Zero or
	// negative keeps the built-in default (defaultMaxSubagents).
	MaxConcurrentSubagents int
	// SubagentOverCap selects the over-cap behavior for foreground Task
	// calls over MaxConcurrentSubagents: "" or "reject" refuses the call
	// at the decision pass (D12); "queue" lets the child hold at its node
	// entry until a slot frees. The subagents.over-cap settings value,
	// injected at assembly like the cap itself.
	SubagentOverCap string
}

// Agent is the compiled coding-agent graph plus its runtime dependencies.
type Agent struct {
	model      language.ChatModel
	boundModel language.ChatModel
	// lastThread records the most recent checkpoint thread id so callers
	// (the one-shot CLI) can tell the user what to pass to --resume-checkpoint.
	lastThread            atomic.Value
	registry              *tools.Registry
	exec                  executor.Executor
	toolList              []coretools.Tool
	toolByName            map[string]coretools.Tool
	systemPrompt          string
	mode                  config.PermissionMode
	workdir               string
	recursionLimit        int
	subagentModel         language.ChatModel
	subagentModelExplicit bool // SubagentModel was pinned in Config
	graph                 *lggraph.CompiledGraph
	// children is the content-addressed subagent registry (subagents.go):
	// one child agent per distinct def content, each registered as a graph
	// subgraph node. Swapped whole by rebuildGraph under a.mu; read via
	// childReg.
	children *childRegistry
	// subagents is the session-scoped registry of ACTIVE foreground
	// subagent children (subagentruns.go): the concurrency cap's accounting
	// (route2), the lifecycle-event source and the Subagents-tab snapshot.
	subagents *subagentRuns
	// saver is the checkpointer the graph was compiled with (nil only when
	// the graph has none). Fresh-input runs reset their thread before
	// starting: the fork layers fresh input onto a thread's latest
	// checkpoint, while woca's turn model starts every fresh run from
	// scratch (see resetThread).
	saver    lgcheckpoint.Saver
	tasks    *TaskManager
	taskList *TaskList
	hooks    *hooks.Runner
	// toolGuards/modelHooks/modelWrappers are the in-process processing
	// plugins (Config.ToolGuards/ModelHooks/ModelWrappers): read-only
	// after New.
	toolGuards    []ToolGuard
	modelHooks    []ModelHook
	modelWrappers []ModelWrapper
	// responseObservers/subagentObservers/notificationObservers are the
	// agent-side Go lifecycle observers (Config.ResponseObservers/
	// SubagentObservers/NotificationObservers — see observers.go):
	// read-only after New.
	responseObservers     []ResponseObserver
	subagentObservers     []SubagentLifecycleObserver
	notificationObservers []NotificationObserver
	skills                []skills.Skill
	compactLimit          int
	summarizer            language.ChatModel
	summarizerExp         bool // Summarizer was pinned in Config; otherwise it follows SetModel
	bus                   *bus.Bus
	// agentName is this session's identity in a team (lead for the
	// interactive session, the teammate name for spawned members).
	agentName string
	// team is the lazily-created agent team (nil until TeamSpawn).
	team       *TeamManager
	perms      *permissions.Rules
	agentDefs  []agents.Definition
	bashPolicy tools.CommandPolicy

	mu       sync.Mutex
	planMode bool
	// rebuildMu/rebuildTimer arm the debounced graph rebuild on subagent
	// def-set changes; rebuildBuild serializes the rebuild bodies
	// (subagents.go). Kept separate from a.mu so the wsCache.Set callback
	// path never blocks on (or nests with) the agent lock.
	rebuildMu    sync.Mutex
	rebuildTimer *time.Timer
	rebuildBuild sync.Mutex
	// grants holds the agent-global session grants when no per-session store
	// was injected (the default adapter's single-session surface; see
	// sessionpolicy.go). Guarded by mu; mutated copy-on-write only.
	grants           map[string]bool
	stopGates        []StopGateFunc
	compactInjectors []CompactInjectFunc
	middlewares      []any
	// promptFor rebuilds the system prompt per run workspace and model
	// (nil = SystemPrompt for every run); wsPrompts caches the results keyed
	// by workspace+model (bounded LRU) and is invalidated by SetSystemPrompt.
	promptFor func(workDir, model string) string
	// promptForCtx, when set, wins over promptFor: the host prompt seam
	// (engine SystemPrompt.ForTurn) — carries the run ctx and turn ordinal,
	// and its results are never cached (the host owns mutability).
	promptForCtx func(ctx context.Context, workDir, model string) string
	wsPrompts    *wsCache[string]
	// skillsForFn/agentsForFn/hooksForFn resolve the per-workspace skill
	// set, subagent definitions and hook runner (nil = the startup values);
	// the ws* caches bound their per-workspace results (LRU).
	skillsForFn func(workdir string) []skills.Skill
	wsSkills    *wsCache[[]skills.Skill]
	agentsForFn func(workdir string) []agents.Definition
	wsAgents    *wsCache[[]agents.Definition]
	hooksForFn  func(workdir string) *hooks.Runner
	wsHooks     *wsCache[*hooks.Runner]
	// spec tracks speculatively executed tool calls started while the model
	// was still streaming (streaming tool execution), keyed by (run id,
	// call id) so concurrent runs on one agent cannot poison each other
	// through reused call ids.
	spec speculativeRegistry
	// runCtxs is the per-run context carrier for speculative execution
	// (see beginRunCtx): run id -> the true run ctx the driver passed into
	// Stream/Invoke/GoalStream. Futures are derived from it so they survive
	// the graph's per-superstep ctx teardown when a sibling tool pauses the
	// graph. Cleaned by EndRun on every run's terminal path.
	runCtxMu sync.Mutex
	runCtxs  map[string]context.Context
	// escalate rebuilds the model at the escalated output cap (optional).
	escalate func() (language.ChatModel, error)
	// toolBudget is the per-round tool-result character budget (0 disables).
	toolBudget int
	// inputs buffers mid-turn user input (queued commands); the mechanics
	// live in internal/agent/queue (queue-extract), the policy in
	// queue_delegate.go.
	inputs queue.Buffer
	// activity is the per-session activity seam (F1): the extracted
	// internal/agent/activity package aggregating the todo/shell/task/cron
	// manager surfaces and the notification queue into the snapshot/action/
	// observer API. This package's public Activity* methods are thin
	// delegations to it (see activity_delegate.go).
	activity *activity.Seam
	// notifyObserver is the optional notification seam (see
	// SetNotificationObserver): fired synchronously from producer goroutines
	// after a notification is queued; guarded by mu and must not block.
	notifyObserver func(QueuedInput)
	// emitSummaries enables async tool-use summary generation; summaries
	// buffers them for non-blocking consumption.
	emitSummaries bool
	toolSummaries toolSummaryBuffer
	// subagent marks Task-spawned agents (see Config.Subagent).
	subagent bool
	// runParent is the spawning parent agent (set by newSubagent): the
	// child's node wrapper reaches back for the parent's run-ctx table (so
	// the child's speculative futures share the parent run's lifetime) and
	// the subagent-runs registry. Nil on root agents.
	runParent *Agent
	// refreshTools re-collects extra tools between turns (optional).
	refreshTools func(ctx context.Context) []coretools.Tool
	refreshMu    sync.Mutex // serializes extra-tool swap commits only (no I/O under it)
	refreshSF    singleflight.Group
	refreshLast  atomic.Int64 // unix nano of last completed refresh
	// baseTools/extraTools split the tool list so refreshes only rebuild the
	// extra part (registry + built-ins stay fixed).
	baseTools  []coretools.Tool
	extraTools []coretools.Tool
	// memory is the optional long-term KV memoryStore for prefetch
	// attachments; wired into mem below.
	// maxTurns caps rounds per turn (0 = unlimited); turns counts rounds.
	maxTurns int
	turns    turnCounter
	// taskState tracks the periodic task summary.
	taskState taskSummaryState
	// cron schedules session-scoped scheduled prompts (ScheduleCron); the
	// host dependency is injected as a notification sink at construction.
	cron *cronScheduler
	// goal holds the persistent-objective state and the running goal loop
	// (goal mode; see goal.go and goalgraph.go).
	goal goalManager
	// mcpAuth runs MCP OAuth flows (the McpAuth tool; optional).
	mcpAuth func(ctx context.Context, server string) error
	// obs records graph/state/session/message events (nil = disabled).
	obs *obslog.Store
	// usage accumulates provider-reported token counts across model calls.
	usage usageTracker
	// mem is the long-term-memory subsystem (engine, KV fallback, prefetch,
	// workspace override, System 2 throttle); see memorystore.go.
	mem memoryRuntime
	// todoState dedups the <todo-state> re-injection: the last snapshot
	// body handed to each session (see todostate.go).
	todoState todoSnapshotState
	// loadSettings re-reads settings for per-run knobs (nil = defaults);
	// shared with the memory runtime and subagent construction.
	loadSettings func() settings.Settings
	// transcriptMu guards lastTranscript: the most recent model-round input
	// state, used by Task fork=true to copy the live conversation.
	transcriptMu   sync.Mutex
	lastTranscript []messages.Message
	// compactFails counts consecutive summarization failures; after
	// maxCompactFails auto-compaction is disabled until a manual compact
	// succeeds (the auto-compact circuit breaker). Guarded by compactMu:
	// serve-mode sessions compact concurrently on this one agent.
	compactMu    sync.Mutex
	compactFails int
	// policy is the optional per-session policy store (Config.PolicySource;
	// see sessionpolicy.go). Set once at New, never mutated; nil keeps the
	// agent-global mode/planMode fields.
	policy SessionPolicySource
}

// setTranscript records the newest model-round input state (fork source).
func (a *Agent) setTranscript(msgs []messages.Message) {
	cp := append([]messages.Message(nil), msgs...)
	a.transcriptMu.Lock()
	a.lastTranscript = cp
	a.transcriptMu.Unlock()
}

// transcriptSnapshot returns a copy of the latest conversation state.
func (a *Agent) transcriptSnapshot() []messages.Message {
	a.transcriptMu.Lock()
	defer a.transcriptMu.Unlock()
	return append([]messages.Message(nil), a.lastTranscript...)
}

// maxCompactFails is the number of consecutive failed summaries after which
// auto-compaction trips its breaker.
const maxCompactFails = 3

// SuperstepsPerRound is the graph-superstep cost of one model⇄tools
// round (model, tools, hooks, and approval supersteps, design §3.1) —
// the documented conversion factor between MaxTurns round budgets and
// RecursionLimit superstep budgets. agentbuild re-exports it.
const SuperstepsPerRound = 4

// New builds and compiles the coding-agent graph.
func New(cfg Config) (*Agent, error) {
	if cfg.Model == nil {
		return nil, fmt.Errorf("agent: model is required")
	}
	if cfg.Registry == nil {
		return nil, fmt.Errorf("agent: tool registry is required")
	}
	if cfg.SystemPrompt == "" {
		cfg.SystemPrompt = "You are a helpful coding assistant."
	}
	if cfg.PermissionMode == "" {
		cfg.PermissionMode = config.ModeDefault
	}
	if cfg.RecursionLimit <= 0 {
		// 200 supersteps ≈ 50 model⇄tools rounds (SuperstepsPerRound = 4:
		// the hooks + approval supersteps, design §3.1). The interactive
		// harness norm is 50+ rounds or unlimited — the old 100-step
		// default (25 rounds) starved SWE-bench-class workloads, where
		// dedicated harnesses run 100+ model calls or none capped.
		cfg.RecursionLimit = 200
	}
	if cfg.MaxTurns > 0 {
		// The recursion cap must never fire before the MaxTurns round
		// cap: derive a floor from the round budget so --max-turns is the
		// authoritative limit (entry/exit superstep slack of 8 included).
		if floor := cfg.MaxTurns*SuperstepsPerRound + 8; cfg.RecursionLimit < floor {
			cfg.RecursionLimit = floor
		}
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = "."
	}

	a := &Agent{
		model:                 cfg.Model,
		registry:              cfg.Registry,
		exec:                  cfg.Exec,
		systemPrompt:          cfg.SystemPrompt,
		mode:                  cfg.PermissionMode,
		workdir:               cfg.WorkDir,
		recursionLimit:        cfg.RecursionLimit,
		subagentModel:         cfg.SubagentModel,
		tasks:                 newTaskManager(),
		taskList:              newTaskList(),
		hooks:                 cfg.Hooks,
		toolGuards:            cfg.ToolGuards,
		modelHooks:            cfg.ModelHooks,
		modelWrappers:         cfg.ModelWrappers,
		responseObservers:     cfg.ResponseObservers,
		subagentObservers:     cfg.SubagentObservers,
		notificationObservers: cfg.NotificationObservers,
		middlewares:           middlewareOf(cfg.Middlewares),
		skills:                cfg.Skills,
		compactLimit:          cfg.CompactThreshold,
		summarizerExp:         !cfg.SummarizerFollowsModel,
		bus:                   cfg.Bus,
		agentName:             LeadName,
		perms:                 cfg.Permissions,
		agentDefs:             cfg.Agents,
		bashPolicy:            cfg.BashPolicy,
		mcpAuth:               cfg.McpAuth,
		escalate:              cfg.MaxTokensEscalator,
		emitSummaries:         cfg.EmitToolUseSummaries,
		subagent:              cfg.Subagent,
		refreshTools:          cfg.RefreshTools,
		maxTurns:              cfg.MaxTurns,
		obs:                   cfg.Obs,
		loadSettings:          cfg.LoadSettings,
		promptFor:             cfg.SystemPromptFor,
		promptForCtx:          cfg.SystemPromptForCtx,
		stopGates:             cfg.StopGates,
		compactInjectors:      cfg.CompactInjectors,
		skillsForFn:           cfg.SkillsFor,
		agentsForFn:           cfg.AgentsFor,
		hooksForFn:            cfg.HooksFor,
		policy:                cfg.PolicySource,
	}
	// The four per-workspace caches are bounded LRU (wsCacheCapacity) — the
	// sync.Map versions grew without bound across distinct workspaces.
	a.wsPrompts = newWSCache[string](wsCacheCapacity)
	a.wsSkills = newWSCache[[]skills.Skill](wsCacheCapacity)
	a.wsAgents = newWSCache[[]agents.Definition](wsCacheCapacity)
	a.wsHooks = newWSCache[*hooks.Runner](wsCacheCapacity)
	// Subagent def-set changes (a resolved workspace's def list arriving or
	// changing — LRU eviction rides a Set too) schedule a debounced parent
	// graph rebuild that re-registers the content-addressed subagent nodes
	// (subagents.go; design §3.2). Installed before the first possible Set.
	a.wsAgents.onChange = func(string, []agents.Definition) { a.scheduleGraphRebuild() }
	a.children = newChildRegistry()
	// Session-scoped active-children registry (subagentruns.go): the
	// fan-out cap's accounting and the Subagents activity surface. The cap
	// comes from Config.MaxConcurrentSubagents (the subagents.max-concurrent
	// settings key, D12); newSubagentRuns falls back to the built-in
	// default for a zero/unset value.
	a.subagents = newSubagentRuns(cfg.MaxConcurrentSubagents, cfg.SubagentOverCap == subagentOverCapQueue)
	// The cron scheduler's only host dependency is the notification queue;
	// the method value is safe to capture before the rest of the wiring
	// because it is only invoked by the scheduler loop, never here. The
	// session-scoped sink matches the session captured on each entry.
	a.cron = newCronScheduler(a.QueueNotificationFor)
	// The activity seam (F1) aggregates the five manager surfaces; the
	// managers above satisfy its interfaces directly (asserted in
	// activity_delegate.go). Built before the OnChange wirings below, which
	// hand the seam's Emit to each manager as its hook destination.
	a.activity = activity.New(activity.Deps{
		Todos:     a.registry.TodoStore(),
		Shells:    a.registry.Background(),
		Tasks:     a.tasks,
		Crons:     a.cron,
		Queue:     &a.inputs,
		Subagents: subagentRunsSeam{runs: a.subagents},
	})
	// The memory runtime takes its dependencies as inputs: the KV store,
	// the engine, the settings loader and a nil-safe obs log sink.
	a.mem.init(cfg.MemoryEngine, cfg.LoadSettings, a.obsLogSink())
	if cfg.ToolResultBudgetChars == 0 {
		a.toolBudget = DefaultToolResultBudgetChars
	} else {
		a.toolBudget = cfg.ToolResultBudgetChars
	}
	if a.subagentModel == nil {
		a.subagentModel = cfg.Model
		a.subagentModelExplicit = false
	} else {
		a.subagentModelExplicit = true
	}
	a.summarizer = cfg.Summarizer
	if cfg.SummarizerFollowsModel && a.summarizer == nil {
		a.summarizer = cfg.Model
	}

	// Wrap in a retry/fallback router when configured.
	runtimeModel := cfg.Model
	if cfg.FallbackModel != nil || cfg.ModelMaxRetries > 0 {
		router, err := model.New(model.Config{
			Primary:    cfg.Model,
			Fallback:   cfg.FallbackModel,
			MaxRetries: cfg.ModelMaxRetries,
			Retryable:  model.IsRetryable,
		})
		if err != nil {
			return nil, err
		}
		runtimeModel = router
	}
	// LLM tracing: every model entering the agent records "chat" spans
	// (one per logical request, retries included in the same span), with
	// the configured model wrappers inside so short-circuited wrapper
	// calls (cache hits) still record. Same wrap as SetModel applies on
	// swaps — the two assembly paths must not diverge.
	runtimeModel = model.Observe(a.wrapModels(runtimeModel))
	a.model = model.Observe(a.wrapModels(a.model))

	base := cfg.Registry.All()
	if cfg.Subagent {
		a.toolList = filterTools(base, "AskUserQuestion", "EnterPlanMode", "ExitPlanMode", "Task", "TaskOutput", "TaskStop", "Skill", "TaskCreate", "TaskGet", "TaskUpdate", "TaskList", "ScheduleCron", "ScheduledTask", "GetGoal", "UpdateGoal")
		a.toolList = append(a.toolList, a.memoryTools()...) // self-crops to read-only
	} else {
		a.toolList = append(append([]coretools.Tool(nil), base...), a.taskTools()...)
		a.toolList = append(a.toolList, a.skillTool()...)
		a.toolList = append(a.toolList, a.taskListTools()...)
		a.toolList = append(a.toolList, a.sendMessageTool()...)
		a.toolList = append(a.toolList, a.teamTools()...)
		a.toolList = append(a.toolList, a.scheduleCronTool()...)
		a.toolList = append(a.toolList, a.worktreeTools()...)
		a.toolList = append(a.toolList, a.mcpAuthTool()...)
		a.toolList = append(a.toolList, a.goalTools()...)
		a.toolList = append(a.toolList, a.memoryTools()...)
		// Middleware-contributed tools merge ahead of the caller's extras
		// (fork ordering: create_agent.go's mergeMiddlewareTools).
		a.toolList = append(a.toolList, a.middlewareTools()...)
		a.toolList = append(a.toolList, cfg.ExtraTools...)
		// Host-plane tool composition (spec 2026-12-09 §1): when the host
		// selected an explicit tool list, the agent-built families above
		// are unselected default-layer members and drop off; a whole-layer
		// reference filters only its exclusions. Nil keeps everything (the
		// CLI posture). Subagents are harness-internal and never filtered.
		if cfg.ToolFilter != nil {
			a.toolList = slices.DeleteFunc(a.toolList, func(t coretools.Tool) bool {
				return !cfg.ToolFilter(t.Name())
			})
		}
	}
	// Split base/extra so between-turn refreshes only rebuild the extra
	// (e.g. MCP) part of the tool set.
	a.extraTools = append([]coretools.Tool(nil), cfg.ExtraTools...)
	a.baseTools = append([]coretools.Tool(nil), a.toolList[:len(a.toolList)-len(a.extraTools)]...)
	a.toolByName = make(map[string]coretools.Tool, len(a.toolList))
	for _, t := range a.toolList {
		a.toolByName[t.Name()] = t
	}

	bound := runtimeModel
	if len(a.toolList) > 0 && bound.Capabilities().ToolCalling {
		b, err := bound.BindTools(a.toolList)
		if err != nil {
			return nil, fmt.Errorf("agent: bind tools: %w", err)
		}
		// BindTools returns bare bound copies that drop the wrapper stack;
		// re-apply it (observation outermost).
		bound = a.rebind(b)
	}
	a.boundModel = bound

	// A Saver is mandatory for in-node interrupts to be resumable: default
	// to the in-process MemorySaver (per-run isolation comes from distinct
	// thread IDs), upgrade to a durable backend when one is injected. The
	// sqlite/postgres saver constructors live behind the assembly layer —
	// the engine core links no database driver; CheckpointDir alone (no
	// injected saver) keeps the in-process saver.
	switch {
	case cfg.Checkpointer != nil:
		a.saver = cfg.Checkpointer
	default:
		a.saver = lgcheckpoint.NewMemorySaver()
	}
	// Graph construction lives in rebuildGraph (subagents.go): the fixed
	// model/hooks/approval/tools topology plus the subagent child subgraph
	// nodes for the current def union. A compile failure fails New, exactly
	// as the inline construction did before the extraction.
	if err := a.rebuildGraph(); err != nil {
		return nil, err
	}
	// Background-shell completions (Bash run_in_background) are delivered as
	// tagged queue notifications after the next tool round, scoped to the
	// session whose run started the shell. A user-initiated stop queues Quiet
	// (D1): attributed, delivered with the next run, never starting one.
	a.registry.Background().SetNotify(func(c tools.ShellCompletion) {
		a.queueBackgroundCompletion(c.Session, c.Text, c.StoppedBy)
	})
	// Background-task completions (Task run_in_background) ride the same
	// session-scoped queue, tag and stop semantics as background shells.
	a.tasks.SetNotify(func(session, text string, stoppedBy tools.StopOrigin) {
		a.queueBackgroundCompletion(session, text, stoppedBy)
	})
	// Activity change seam (B7): one observer for the four session-scoped
	// managers, wired exactly once and as early as possible — shells capture
	// onChange per Start and tasks per start, so anything started before
	// this would miss the hook. SetActivityObserver only swaps the
	// destination; these wirings are permanent.
	a.registry.Background().SetOnChange(func(session string) { a.activity.Emit(session, activity.KindShells) })
	a.tasks.SetOnChange(func(session string) { a.activity.Emit(session, activity.KindTasks) })
	a.cron.SetOnChange(func(session string) { a.activity.Emit(session, activity.KindCrons) })
	a.registry.TodoStore().SetOnChange(func(session string) { a.activity.Emit(session, activity.KindTodos) })
	a.subagents.SetOnChange(func(session string) { a.activity.Emit(session, activity.KindSubagents) })
	return a, nil
}

// execute runs a tool by name from the agent's full tool set.
func (a *Agent) execute(ctx context.Context, name string, args map[string]any) coretools.Result {
	if name == "Bash" {
		if cmd, ok := args["command"].(string); ok {
			if allowed, reason := a.bashPolicy.Allow(cmd); !allowed {
				return coretools.Result{Content: "Error: " + reason}
			}
		}
	}
	a.mu.Lock()
	t, ok := a.toolByName[name]
	a.mu.Unlock()
	if !ok {
		return coretools.Result{Content: fmt.Sprintf("Error: unknown tool %q", name)}
	}
	res, err := t.Invoke(ctx, args)
	if err != nil {
		return coretools.Result{Content: fmt.Sprintf("Error: %v", err)}
	}
	return res
}

// route is route1 (design §3.1): an AI message with tool calls enters the
// gate supersteps (hooks → approval → tools); anything else ends the turn —
// except a meta-carrying subagent child (a Send-driven subgraph task), whose
// final no-tool-call AI message routes to the child-exit terminal instead:
// that node emits the parent-targeted Command backfilling the report
// (design §3.2, audit fix C2). A router may only return node names and
// Sends, so the Command itself is raised by the terminal NODE.
func (a *Agent) route(rt lgruntime.Runtime, state map[string]any) ([]any, error) {
	msgs := MessagesFrom(state)
	if len(msgs) == 0 {
		return []any{lgtypes.END}, nil
	}
	last := msgs[len(msgs)-1]
	a.mu.Lock()
	hasTools := len(a.toolList) > 0
	a.mu.Unlock()
	if last.Role == messages.RoleAI && len(last.ToolCalls) > 0 && hasTools {
		return []any{nodeHooks}, nil
	}
	if a.subagent && subagentMetaFrom(state).ParentCallID != "" {
		return []any{nodeChildExit}, nil
	}
	return []any{lgtypes.END}, nil
}

// checkPermission's production successor is evalPermission (approval.go);
// the pure evaluation order it implements — explicit rules, then session
// grants (never past a deny or ask rule, never while plan is enforced), then
// the mode arms with the plan override — is documented there.

func (a *Agent) askPermission(ctx context.Context, call messages.ToolCall) (bool, error) {
	// PermissionRequest hooks run before the interrupt: a hook may
	// pre-approve or pre-deny without bothering the user.
	if h := a.hooksFor(ctx); h != nil {
		d, err := h.PermissionRequest(ctx, call.Name, call.Args)
		if err == nil && d.Decision != "" {
			return d.Decision == "allow", nil
		}
	}
	req := PermissionRequest{
		ToolName:   call.Name,
		ToolArgs:   call.Args,
		Reason:     toolReason(call),
		IsReadOnly: a.isReadOnly(call.Name, call.Args),
	}
	// Notification hooks fire immediately before the permission interrupt
	// (desktop notifiers and the like); their output is not injected. The
	// Go Notified observers run right after the shell hook (Notification's
	// in-process twin — see observers.go).
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.Notification(ctx, "permission required: "+call.Name)
	}
	a.notifyNotificationObservers(ctx, "permission required: "+call.Name)
	answer := decodeResumeValue(decodeInterruptPayload(lggraph.Interrupt(ctx, encodeInterruptPayload(req))))
	return parseAnswer(answer), nil
}

// newSubagent builds a Task-spawned subagent reusing the same model and
// permission mode, with the subagent prompt and a reduced tool set. It
// returns an error instead of panicking: the callers run inside tool
// goroutines, where a panic would take down the whole process. The context
// carries the parent run's workspace, which the subagent inherits (its
// prompt, tools and memory calls stay scoped to the same session).
func (a *Agent) newSubagent(ctx context.Context, def *agents.Definition) (*Agent, error) {
	ws := a.memoryWorkspaceCtx(ctx)
	// The sub-registry resolves executors per invocation (Registry.ExecFor:
	// run executor from the ctx first, a.exec as fallback), so the parent
	// run's executor override — a per-run sandbox — flows into subagent
	// tool calls with the ctx unchanged (see TestSubregistryResolvesRunExecutor).
	// The registry stays per-workspace EXCEPT the background-shell manager,
	// which is the parent's (graph-native HITL §3.7, A6): subagent shells
	// land in the session's shared manager — ids never collide across the
	// main graph and children, and every shell carries its initiator
	// (BackgroundShellStatus.Owner).
	reg := tools.NewRegistryWithBackground(ws, a.exec, a.registry.Background())
	sysPrompt := prompt.SubagentPrompt(ws)
	if def != nil && def.Prompt != "" {
		sysPrompt = def.Prompt
	}
	// The child's mode is its fallback only: when its ctx carries the
	// parent's session (the run ctx the subgraph runs under), the live
	// per-session policy wins (see policyFor).
	mode := a.Mode()
	sub, err := New(Config{
		Model:          a.subagentModel,
		Registry:       reg,
		Exec:           a.exec,
		SystemPrompt:   sysPrompt,
		PermissionMode: mode,
		RecursionLimit: a.recursionLimit,
		WorkDir:        ws,
		Subagent:       true,
		MemoryEngine:   a.MemoryEngine(), // read-only memory tools stay available
		LoadSettings:   a.loadSettings,
		// Share the parent's saver so a paused subagent resumes across processes when the parent is durable (and in-process otherwise).
		Checkpointer: a.saver,
		// The child compacts like its parent: the same limit, and the
		// parent's summarizer for this child's lifetime.
		CompactThreshold: a.compactLimit,
		Summarizer:       a.summarizerModel(),
		// The subagent runs inside the parent's trust boundary (audit A10/A2):
		// the parent's explicit permission rules, hooks (static runner plus
		// per-workspace resolver) and in-process guards apply to the child's
		// own tool calls too. Live values, not spawn-time snapshots — the
		// child re-reads them on every gate, exactly like the parent.
		Permissions:  a.perms,
		Hooks:        a.hooks,
		HooksFor:     a.hooksForFn,
		ToolGuards:   a.toolGuards,
		PolicySource: a.policy,
		// The in-process processing planes are the parent's trust boundary
		// too: model hooks, model wrappers, stop gates, compact injectors
		// and the middleware stack apply to the child's rounds exactly as
		// to the parent's — interception must not silently stop at the
		// Task boundary.
		ModelHooks:       a.modelHooks,
		ModelWrappers:    a.modelWrappers,
		StopGates:        a.stopGates,
		CompactInjectors: a.compactInjectors,
		Middlewares:      a.middlewares,
		// The agent-side Go lifecycle observers inherit with them: the
		// child's model responses, subagent spawns and permission
		// notifications observe through the parent's seams too.
		ResponseObservers:     a.responseObservers,
		SubagentObservers:     a.subagentObservers,
		NotificationObservers: a.notificationObservers,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: build subagent: %w", err)
	}
	// The child reaches back for the parent's run-ctx table (speculative
	// futures share the parent run's lifetime) and the subagent-runs
	// registry (its child-side node wrapper feeds both).
	sub.runParent = a
	if def != nil && len(def.Tools) > 0 {
		sub.toolList = allowTools(sub.toolList, def.Tools)
		sub.toolByName = make(map[string]coretools.Tool, len(sub.toolList))
		for _, t := range sub.toolList {
			sub.toolByName[t.Name()] = t
		}
		if len(sub.toolList) > 0 && sub.model.Capabilities().ToolCalling {
			if b, err := sub.model.BindTools(sub.toolList); err == nil {
				sub.boundModel = b
			}
		}
	}
	// Subagents share the parent's memory workspace so reads stay scoped to
	// the same run (writes are already cropped out of their tool set).
	sub.SetMemoryWorkspace(ws)
	return sub, nil
}

// allowTools keeps only the tools whose names are in the allowed set.
func allowTools(list []coretools.Tool, allowed []string) []coretools.Tool {
	keep := make(map[string]bool, len(allowed))
	for _, n := range allowed {
		keep[n] = true
	}
	out := make([]coretools.Tool, 0, len(list))
	for _, t := range list {
		if keep[t.Name()] {
			out = append(out, t)
		}
	}
	return out
}

func toolReason(call messages.ToolCall) string {
	switch call.Name {
	case "Bash":
		if c, ok := call.Args["command"].(string); ok {
			if tools.IsDestructiveCommand(c) {
				return "Run destructive command (⚠): " + c
			}
			return "Run command: " + c
		}
	case "Write", "Edit":
		if p, ok := call.Args["file_path"].(string); ok {
			return call.Name + " " + p
		}
	case "remember_fact":
		if c, ok := call.Args["content"].(string); ok {
			return call.Name + ": " + c
		}
	case "index_code":
		root := "(working directory)"
		if r, ok := call.Args["root"].(string); ok && r != "" {
			root = r
		}
		return "Index source into memory DB: " + root +
			" (reads source tree; writes only to the memory DB)"
	}
	return call.Name
}

func parseAnswer(v any) bool {
	switch s := v.(type) {
	case bool:
		return s
	case string:
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "y" || s == "yes" || s == "allow" || s == "approve" || s == "a" || s == "true" || s == "1"
	default:
		return false
	}
}

func formatAskUserAnswers(questions []tools.Question, answers []string) string {
	var b strings.Builder
	for i, q := range questions {
		ans := "(no answer)"
		if i < len(answers) {
			ans = answers[i]
		}
		fmt.Fprintf(&b, "Q: %s\nA: %s\n", q.Question, ans)
	}
	return b.String()
}

func decodeArgs(args map[string]any, out any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func filterTools(list []coretools.Tool, exclude ...string) []coretools.Tool {
	skip := map[string]bool{}
	for _, name := range exclude {
		skip[name] = true
	}
	out := make([]coretools.Tool, 0, len(list))
	for _, t := range list {
		if !skip[t.Name()] {
			out = append(out, t)
		}
	}
	return out
}
