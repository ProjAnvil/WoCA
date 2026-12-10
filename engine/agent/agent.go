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
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"runtime/debug"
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
	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/cpserde"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/model"
	"github.com/projanvil/woca/engine/obslog"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/prompt"
	"github.com/projanvil/woca/engine/runws"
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
	skills        []skills.Skill
	compactLimit  int
	summarizer    language.ChatModel
	summarizerExp bool // Summarizer was pinned in Config; otherwise it follows SetModel
	bus           *bus.Bus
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
		model:            cfg.Model,
		registry:         cfg.Registry,
		exec:             cfg.Exec,
		systemPrompt:     cfg.SystemPrompt,
		mode:             cfg.PermissionMode,
		workdir:          cfg.WorkDir,
		recursionLimit:   cfg.RecursionLimit,
		subagentModel:    cfg.SubagentModel,
		tasks:            newTaskManager(),
		taskList:         newTaskList(),
		hooks:            cfg.Hooks,
		toolGuards:       cfg.ToolGuards,
		modelHooks:       cfg.ModelHooks,
		modelWrappers:    cfg.ModelWrappers,
		skills:           cfg.Skills,
		compactLimit:     cfg.CompactThreshold,
		summarizerExp:    !cfg.SummarizerFollowsModel,
		bus:              cfg.Bus,
		agentName:        LeadName,
		perms:            cfg.Permissions,
		agentDefs:        cfg.Agents,
		bashPolicy:       cfg.BashPolicy,
		mcpAuth:          cfg.McpAuth,
		escalate:         cfg.MaxTokensEscalator,
		emitSummaries:    cfg.EmitToolUseSummaries,
		subagent:         cfg.Subagent,
		refreshTools:     cfg.RefreshTools,
		maxTurns:         cfg.MaxTurns,
		obs:              cfg.Obs,
		loadSettings:     cfg.LoadSettings,
		promptFor:        cfg.SystemPromptFor,
		promptForCtx:     cfg.SystemPromptForCtx,
		stopGates:        cfg.StopGates,
		compactInjectors: cfg.CompactInjectors,
		skillsForFn:      cfg.SkillsFor,
		agentsForFn:      cfg.AgentsFor,
		hooksForFn:       cfg.HooksFor,
		policy:           cfg.PolicySource,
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
	a.subagents = newSubagentRuns(cfg.MaxConcurrentSubagents)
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

// currentGraph snapshots the compiled graph for one run: rebuildGraph
// swaps the pointer under a.mu on subagent def-set changes, and every run
// entry point pins the instance it starts with, so a rebuild landing
// mid-run never changes that run's topology.
func (a *Agent) currentGraph() *lggraph.CompiledGraph {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.graph
}

// Graph returns the compiled graph for streaming/resume.
func (a *Agent) Graph() *lggraph.CompiledGraph { return a.currentGraph() }

// Obs returns the observability store (nil when not wired).
func (a *Agent) Obs() *obslog.Store { return a.obs }

// SubagentsCap reports the configured foreground-subagent concurrency cap
// (graph-native HITL D12): the subagents.max-concurrent settings value the
// agent was assembled with (Config.MaxConcurrentSubagents), or the built-in
// default when unset. Route2 rejects over-cap Task calls with this number.
func (a *Agent) SubagentsCap() int { return a.subagents.capLimit() }

// ActiveTeammateCount reports live teammates across the agent's team (0 when
// no team exists). For /api/stats.
func (a *Agent) ActiveTeammateCount() int {
	a.mu.Lock()
	team := a.team
	a.mu.Unlock()
	if team == nil {
		return 0
	}
	return team.ActiveCount()
}

// RunningTaskCount reports running background tasks. For /api/stats.
func (a *Agent) RunningTaskCount() int {
	return a.tasks.RunningCount()
}

// LSPStats reports pooled/broken LSP servers from the tool registry.
func (a *Agent) LSPStats() (active, broken int) {
	if a.registry == nil {
		return 0, 0
	}
	return a.registry.LSPStats()
}

// SetObsRun scopes subsequent observability events to one workspace/session/
// run. Harnesses call it at run start; recording itself is gated by the
// store's enabled flag.
func (a *Agent) SetObsRun(workspace, session, run string) {
	if a.obs == nil {
		return
	}
	name := workspace
	if name != "" {
		name = filepath.Base(name)
	}
	a.obs.SetContext(workspace, name, session, run)
}

// SetMemoryWorkspace scopes memory-engine calls to one workspace for runs
// without a ctx-scoped value: the TUI/REPL pins it to the workdir at startup
// and subagents inherit the parent's value at fork. The web server does NOT
// set it per-run (concurrent runs would race on this agent-wide field);
// instead each serve-mode run wraps its ctx with WithMemoryWorkspace, which
// resolution prefers (ctx value → this field → workdir; see memws.go).
func (a *Agent) SetMemoryWorkspace(ws string) {
	a.mem.SetWorkspace(ws)
}

// memoryWorkspace resolves the run workspace fallback chain tail: the
// runtime's explicit override, else the agent workdir. The ctx-value head
// of the chain is applied by memoryWorkspaceCtx.
func (a *Agent) memoryWorkspace() string {
	if ws, ok := a.mem.Workspace(); ok {
		return ws
	}
	return a.workdir
}

// MemoryWorkspace returns the current memory workspace (exported for the
// console and web wiring).
func (a *Agent) MemoryWorkspace() string { return a.memoryWorkspace() }

// MemoryEngine returns the current memory engine (nil = disabled).
func (a *Agent) MemoryEngine() memory.Engine {
	return a.mem.Engine()
}

// SetMemoryEngine swaps the memory engine whole-pointer (settings rebuild).
// In-flight calls keep the old engine; the caller delays Close.
func (a *Agent) SetMemoryEngine(m memory.Engine) {
	a.mem.SetEngine(m)
}

// obsLogSink adapts the observability store into the nil-safe log function
// the memory runtime expects.
func (a *Agent) obsLogSink() func(level, event string, fields map[string]any) {
	return func(level, event string, fields map[string]any) {
		if a.obs != nil {
			a.obs.Log(level, event, fields)
		}
	}
}

// beginMemoryPrefetch starts the turn's relevant-memory recall; the host
// resolves the workspace (ctx value → override → workdir) and hands it over.
func (a *Agent) beginMemoryPrefetch(ctx context.Context, msgs []messages.Message) {
	a.mem.Begin(ctx, msgs, a.memoryWorkspaceCtx(ctx))
}

// takeMemoryAttachments consumes the settled prefetch as attachment
// messages (nil-safe when nothing settled). The run-scoped ctx wins; a
// scope-less ctx (CLI single-run paths) falls back to the agent-level slot.
func (a *Agent) takeMemoryAttachments(ctx context.Context) []messages.Message {
	return a.mem.TakeAttachments(ctx)
}

// SystemPrompt returns the agent's system prompt.
func (a *Agent) SystemPrompt() string { return a.systemPrompt }

// Mode returns the current permission mode: the unnamed ("") session's
// policy — the per-session store's base entry when one is wired, the
// agent-global field otherwise (single-session surfaces).
func (a *Agent) Mode() config.PermissionMode {
	return a.policyFor(context.Background()).Mode
}

// SetMode sets the permission mode of the unnamed ("") session. Safe to call
// while a run is in flight (the web API does); runs resolve their own
// session's policy through the ctx carrier (see policyFor).
func (a *Agent) SetMode(m config.PermissionMode) { a.SetModeFor("", m) }

// SetModeFor sets the permission mode of one session, routed through the
// agent's policy source (the injected per-session store, or the agent-global
// fields when none was wired — the TUI/console single-session form).
func (a *Agent) SetModeFor(session string, m config.PermissionMode) {
	if a.policy != nil {
		a.policy.SetMode(session, m)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = m
}

// PlanMode reports whether the unnamed ("") session is currently in plan
// mode (the per-session store's base entry when wired, the agent-global
// flag otherwise).
func (a *Agent) PlanMode() bool {
	return a.policyFor(context.Background()).Plan
}

// SetPlanMode sets the plan-mode state of the unnamed ("") session (used to
// restore a resumed session).
func (a *Agent) SetPlanMode(v bool) { a.SetPlanModeFor("", v) }

// SetPlanModeFor sets the plan-mode state of one session through the policy
// source.
func (a *Agent) SetPlanModeFor(session string, v bool) {
	if a.policy != nil {
		a.policy.SetPlan(session, v)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planMode = v
}

// policyFor resolves the effective session policy for a run: the ctx-carried
// per-session source first (serve-mode runs carry their session via
// WithSessionPolicy), then the agent's injected store under the unnamed
// session, and finally the agent-global mode/planMode/grants fields —
// today's single-session behavior, unchanged for the TUI, CLI and tests.
func (a *Agent) policyFor(ctx context.Context) *SessionPolicy {
	if session, src, ok := SessionPolicyFrom(ctx); ok {
		if p := src.For(session); p != nil {
			return p
		}
	}
	if a.policy != nil {
		if p := a.policy.For(""); p != nil {
			return p
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return &SessionPolicy{Mode: a.mode, Plan: a.planMode, Grants: copyGrants(a.grants)}
}

// addGrantGlobal writes one agent-global session grant (the default
// source's backing store; see sessionpolicy.go). Copy-on-write so policyFor
// snapshots never share the map being mutated.
func (a *Agent) addGrantGlobal(key string, on bool) {
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.grants = withGrant(a.grants, key, on)
}

// planModeFor reports the run's session plan flag (see policyFor).
func (a *Agent) planModeFor(ctx context.Context) bool {
	return a.policyFor(ctx).Plan
}

// setPlanModeFor writes the run's session plan flag through the ctx-carried
// source when the run carries one (per-session isolation), otherwise through
// the agent-level source (SetPlanModeFor).
func (a *Agent) setPlanModeFor(ctx context.Context, v bool) {
	if session, src, ok := SessionPolicyFrom(ctx); ok {
		src.SetPlan(session, v)
		return
	}
	a.SetPlanModeFor("", v)
}

// SetTodos restores the unscoped ("") todo list from a persisted snapshot —
// the single-session list TUI/REPL/CLI have always used.
func (a *Agent) SetTodos(todos []tools.Todo) { a.SetTodosFor("", todos) }

// SetTodosFor replaces the todo list of the given run-scope session (used to
// restore a web session's persisted todos).
func (a *Agent) SetTodosFor(session string, todos []tools.Todo) {
	a.registry.TodoStore().Set(session, todos)
}

// TodosFor returns the todo list of the given run-scope session plus its
// last-update time. ok=false means the session has never written a list,
// distinguishing it from a list cleared to empty.
func (a *Agent) TodosFor(session string) ([]tools.Todo, time.Time, bool) {
	return a.registry.TodoStore().Get(session)
}

// SetTasks restores the task list from a persisted snapshot.
func (a *Agent) SetTasks(tasks []TaskRecord) { a.currentTaskList().Restore(tasks) }

// Todos returns the current unscoped ("") todo list — the single-session
// list TUI/REPL/CLI have always read.
func (a *Agent) Todos() []tools.Todo {
	todos, _, _ := a.TodosFor("")
	return todos
}

// Tasks returns the current task list.
func (a *Agent) Tasks() []TaskRecord { return a.currentTaskList().List() }

// Skills returns the loaded skills.
func (a *Agent) Skills() []skills.Skill { return a.skills }

// SetSkills replaces the loaded skills at runtime (tests, hot reload).
func (a *Agent) SetSkills(list []skills.Skill) { a.skills = list }

// HookSummary lists configured hook events (for /doctor); nil when no hook
// runner is attached.
func (a *Agent) HookSummary() []string {
	if a.hooks == nil {
		return nil
	}
	return a.hooks.Configured()
}

// PermissionRuleCounts reports the explicit allow/deny/ask rule counts (for
// /doctor); zeros when no rules file was loaded.
func (a *Agent) PermissionRuleCounts() (allow, deny, ask int) {
	if a.perms == nil {
		return 0, 0, 0
	}
	return len(a.perms.Allow), len(a.perms.Deny), len(a.perms.Ask)
}

// AgentDefinitions returns the loaded custom subagent definitions (/agents).
func (a *Agent) AgentDefinitions() []agents.Definition { return a.agentDefs }

// SkillsIn resolves the skill set visible to a run with the given context
// (workspace-scoped; exported for the web completions endpoint).
func (a *Agent) SkillsIn(ctx context.Context) []skills.Skill { return a.skillsFor(ctx) }

// AgentDefinitionsIn resolves the custom subagent definitions visible to a
// run with the given context (workspace-scoped).
func (a *Agent) AgentDefinitionsIn(ctx context.Context) []agents.Definition { return a.agentsFor(ctx) }

// SetAgentDefinitions replaces the custom subagent definitions at runtime
// (used by the /agents manager to refresh after edits; call when idle).
// The def-set change schedules a debounced graph rebuild so the subagent
// child registry re-registers its content-addressed nodes (subagents.go).
func (a *Agent) SetAgentDefinitions(defs []agents.Definition) {
	a.mu.Lock()
	a.agentDefs = defs
	a.mu.Unlock()
	a.scheduleGraphRebuild()
}

// SetSystemPrompt swaps the system prompt at runtime (the /output-style
// command). When a SystemPromptFor builder is wired the builder owns the
// prompt: the swap degrades to a cache invalidation so the next run rebuilds
// with live settings. Call when idle, not while a run is in flight.
func (a *Agent) SetSystemPrompt(s string) {
	if s == "" {
		return
	}
	a.mu.Lock()
	a.systemPrompt = s
	a.mu.Unlock()
	a.InvalidateWorkspacePrompts()
}

// InvalidateWorkspacePrompts drops the cached per-workspace system prompts so
// the next run in each workspace rebuilds them (style or model changes).
func (a *Agent) InvalidateWorkspacePrompts() {
	a.wsPrompts.Clear()
}

// systemPromptFor resolves the system prompt for one run. With a builder
// wired, every run (base workspace included) gets a prompt built for its
// workspace and the active model, cached per workspace+model — swapping the
// model (SetModel) therefore refreshes the model name without any explicit
// invalidation. Without a builder the startup prompt applies as-is.
func (a *Agent) systemPromptFor(ctx context.Context) string {
	if a.promptForCtx != nil {
		// The host seam: verbatim, uncached — the host owns the prompt.
		ws := a.workdir
		if v, ok := runws.From(ctx); ok && v != "" {
			ws = v
		}
		return a.promptForCtx(ctx, ws, a.CurrentModelName())
	}
	if a.promptFor == nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.systemPrompt
	}
	ws := a.workdir
	if v, ok := runws.From(ctx); ok && v != "" {
		ws = v
	}
	model := a.CurrentModelName()
	key := ws + "\x00" + model
	if p, ok := a.wsPrompts.Get(key); ok {
		return p
	}
	p := a.promptFor(ws, model)
	a.wsPrompts.Set(key, p)
	return p
}

// skillsFor resolves the skill set for the calling run's workspace (the
// startup set when no loader is wired or the run carries no workspace).
func (a *Agent) skillsFor(ctx context.Context) []skills.Skill {
	if a.skillsForFn == nil {
		return a.skills
	}
	ws, ok := runws.From(ctx)
	if !ok || ws == "" {
		return a.skills
	}
	if v, ok := a.wsSkills.Get(ws); ok {
		return v
	}
	list := a.skillsForFn(ws)
	a.wsSkills.Set(ws, list)
	return list
}

// agentsFor resolves custom subagent definitions for the calling run's
// workspace (the startup set when no loader is wired).
func (a *Agent) agentsFor(ctx context.Context) []agents.Definition {
	if a.agentsForFn == nil {
		return a.agentDefs
	}
	ws, ok := runws.From(ctx)
	if !ok || ws == "" {
		return a.agentDefs
	}
	if v, ok := a.wsAgents.Get(ws); ok {
		return v
	}
	list := a.agentsForFn(ws)
	a.wsAgents.Set(ws, list)
	return list
}

// hooksFor resolves the hook runner for the calling run's workspace (the
// startup runner when no loader is wired). May return nil; every call site
// nil-checks before use.
func (a *Agent) hooksFor(ctx context.Context) *hooks.Runner {
	if a.hooksForFn == nil {
		return a.hooks
	}
	ws, ok := runws.From(ctx)
	if !ok || ws == "" {
		return a.hooks
	}
	if v, ok := a.wsHooks.Get(ws); ok {
		return v
	}
	h := a.hooksForFn(ws)
	a.wsHooks.Set(ws, h)
	return h
}

// NewState builds the initial graph state: the run's system prompt followed
// by the provided conversation history. The context carries the run
// workspace (see WithRunWorkspace), which selects the environment the model
// is told about.
func (a *Agent) NewState(ctx context.Context, history []messages.Message) map[string]any {
	msgs := make([]messages.Message, 0, len(history)+1)
	msgs = append(msgs, messages.System(a.systemPromptFor(ctx)))
	msgs = append(msgs, history...)
	return map[string]any{"messages": msgs}
}

// CompactThreshold returns the auto-compaction token threshold in effect
// for the live model (0 = disabled): the configured number, or the share of
// the model's context window that AutoCompactThreshold derives.
func (a *Agent) CompactThreshold() int { return a.compactThreshold() }

// ToolNames returns the sorted names of every tool the agent can call
// (built-ins plus MCP extras).
func (a *Agent) ToolNames() []string {
	a.mu.Lock()
	list := a.toolList
	a.mu.Unlock()
	names := make([]string, 0, len(list))
	for _, t := range list {
		names = append(names, t.Name())
	}
	slices.Sort(names)
	return names
}

// SetModel swaps the chat model used by the model node at runtime, rebinding
// the tool set. Safe to call while a run is in flight (the settings API and
// thinking-level endpoint do): the model snapshot is taken under a.mu and the
// swap is committed under it. Every model entering the agent is wrapped with
// the chat-span decorator here — the one seam shared by the initial build,
// settings swaps and fallback recovery, in every deployment form.
func (a *Agent) SetModel(m language.ChatModel) error {
	if m == nil {
		return fmt.Errorf("agent: model is required")
	}
	raw := m // the unwrapped model: the summarizer's form (see the swap below)
	m = model.Observe(a.wrapModels(m))
	a.mu.Lock()
	tools := a.toolList
	a.mu.Unlock()
	bound := m
	if len(tools) > 0 && bound.Capabilities().ToolCalling {
		b, err := bound.BindTools(tools)
		if err != nil {
			return fmt.Errorf("agent: bind tools: %w", err)
		}
		// BindTools drops the wrapper stack on the bare bound copy; the
		// rebind helper re-applies it with observation outermost.
		bound = a.rebind(b)
	}
	a.mu.Lock()
	a.model = m
	a.boundModel = bound
	// The subagent children captured the previous model at their build (an
	// unset SubagentModel inherits cfg.Model at New). A settings hot-swap
	// that only rebinds the parent would leave every fan-out child on the
	// dead old provider — refresh the inherited subagent model and rebuild
	// the child registry so the next fan-out dispatches on the new one.
	if !a.subagentModelExplicit {
		a.subagentModel = m
	}
	// Same for a summarizer bound to the chat model (SummarizerFollowsModel):
	// left behind, every summarization after the switch would run on the
	// previous provider and its credentials. The failures counted against
	// that one do not carry over to the new model.
	if !a.summarizerExp {
		a.summarizer = raw
		a.compactMu.Lock()
		a.compactFails = 0
		a.compactMu.Unlock()
	}
	a.mu.Unlock()
	if !a.subagent && a.graph != nil {
		// Synchronous, not debounced: a settings swap is rare, and the
		// debounced rebuild would leave the still-registered old child
		// serving lookups (childForNode only flushes on a miss) — the very
		// staleness this fix exists to remove. Bare test agents (no graph)
		// skip it.
		a.flushGraphRebuild()
	}
	return nil
}

// LastThreadID returns the checkpoint thread id of the most recent turn
// ("" before the first turn).
func (a *Agent) LastThreadID() string {
	if v, ok := a.lastThread.Load().(string); ok {
		return v
	}
	return ""
}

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
	res, err := g.InvokeWithOptions(ctx, a.NewState(ctx, history), lggraph.Options{ThreadID: threadID})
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
	a.lastThread.Store(threadID)
	before, summaries := compact.EstimateTokens(history), compact.SummaryCount(history)
	history = a.CompactHistory(ctx, history)
	history = a.prependQueued(ctx, history) // run-start delivery; see runTurn
	a.resetThread(ctx, threadID)
	g := a.currentGraph() // pin: see runTurn
	stream := g.Stream(ctx, a.NewState(ctx, history), lggraph.StreamOptions{
		Options: lggraph.Options{ThreadID: threadID, RecursionLimit: budget},
		Modes:   streamModes,
	})
	if compact.SummaryCount(history) <= summaries {
		return stream
	}
	// The conversation was summarized ahead of this run's first request:
	// say so before the run's own chunks.
	note := lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: CompactionNote{Before: before, After: compact.EstimateTokens(history)}}
	return func(yield func(lggraph.StreamChunk, error) bool) {
		if yield(note, nil) {
			stream(yield)
		}
	}
}

// resumeStreamWithBudget is the interrupt-resume counterpart of
// streamWithBudget, keeping the cycle's budget across a pause. It runs the
// same subagent-node pre-check as Resume (carried Task-6 review ruling): the
// runner's interactive resume enters through ResumeStream, and a paused plan
// referencing a def that no longer exists must fail naming the def instead of
// the executor's generic unknown-node error.
func (a *Agent) resumeStreamWithBudget(ctx context.Context, threadID string, resumeValue any, budget int) iter.Seq2[lggraph.StreamChunk, error] {
	a.beginRunCtx(specRunID(ctx), ctx) // see streamWithBudget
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
		return g.Stream(ctx, nil, lggraph.StreamOptions{
			Options: lggraph.Options{ThreadID: threadID, RecursionLimit: budget},
			Modes:   streamModes,
		})
	}
	if err := a.checkResumableSubagents(ctx, threadID); err != nil {
		return errorStream(err)
	}
	return g.Stream(ctx, nil, lggraph.StreamOptions{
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
	})
}

// errorStream is a one-error chunk stream (resumeStreamWithBudget's
// pre-check failure path).
func errorStream(err error) iter.Seq2[lggraph.StreamChunk, error] {
	return func(yield func(lggraph.StreamChunk, error) bool) {
		yield(lggraph.StreamChunk{}, err)
	}
}

// CompactHistory compacts history when auto-compaction is enabled and the
// token estimate exceeds the threshold; otherwise it returns history unchanged.
// It first snips old tool results and micro-compacts large ones, then (if still
// over budget) summarizes the head. After maxCompactFails consecutive
// summarization failures the breaker trips and auto-compaction is skipped.
func (a *Agent) CompactHistory(ctx context.Context, history []messages.Message) []messages.Message {
	if a.compactThreshold() <= 0 || a.summarizerModel() == nil {
		return history
	}
	if a.autoCompactTripped() {
		return history // breaker tripped; /compact can still force it
	}
	// The error is the summarizer's; the breaker above is what acts on it.
	out, _ := a.autoCompact(ctx, history)
	return out
}

// ErrCompactUnavailable is returned by ForceCompact when no summarizer is
// configured, so there is nothing to summarize with.
var ErrCompactUnavailable = errors.New("agent: compaction needs a summarizer model")

// ErrCompactBlocked is returned by ForceCompact when a PreCompact hook
// refused the compaction.
var ErrCompactBlocked = errors.New("agent: compaction blocked by a PreCompact hook")

// ForceCompact compacts history on demand (the /compact command): the
// manual rule, whatever the auto-compact threshold is — everything ahead of
// the latest turn is summarized and that turn stays. It ignores — and on
// success resets — the auto-compaction breaker. It reports
// ErrCompactUnavailable, ErrCompactBlocked, or the summarizer's error; a
// conversation with nothing ahead of its latest turn comes back unchanged
// without one.
func (a *Agent) ForceCompact(ctx context.Context, history []messages.Message) ([]messages.Message, error) {
	summarizer := a.summarizerModel()
	if summarizer == nil {
		return history, ErrCompactUnavailable
	}
	if h := a.hooksFor(ctx); h != nil {
		if _, blocked, err := h.PreCompact(ctx); err == nil && blocked {
			return history, ErrCompactBlocked
		}
	}
	// The kept turn may hold a quarter of the auto-compact tail budget: a
	// manual compaction frees more than the automatic one.
	keep := 0
	if limit := a.compactThreshold(); limit > 0 {
		keep = limit / 4
	}
	out, err := compact.CompactKeepingLastTurn(ctx, history, keep, SummarizeWithModel(summarizer))
	if err != nil {
		return history, fmt.Errorf("agent: summarize: %w", err)
	}
	a.compactMu.Lock()
	a.compactFails = 0
	a.compactMu.Unlock()
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.PostCompact(ctx)
	}
	return out, nil
}

// autoCompact runs the auto-compaction pipeline: old tool results are
// snipped and large ones micro-compacted, then a history still over the
// limit has its head summarized. A failed summary counts against the
// breaker.
func (a *Agent) autoCompact(ctx context.Context, history []messages.Message) ([]messages.Message, error) {
	if h := a.hooksFor(ctx); h != nil {
		if _, blocked, err := h.PreCompact(ctx); err == nil && blocked {
			return history, nil // PreCompact hook blocked compaction
		}
	}
	limit := a.compactThreshold()
	history = compact.Snip(history, limit*4)
	history = compact.Microcompact(history, 10, 2000)
	if compact.EstimateTokens(history) <= limit {
		return history, nil
	}
	out, err := compact.Compact(ctx, history, limit, SummarizeWithModel(a.summarizerModel()))
	if err != nil {
		a.compactMu.Lock()
		a.compactFails++
		a.compactMu.Unlock()
		return history, fmt.Errorf("agent: summarize: %w", err)
	}
	a.compactMu.Lock()
	a.compactFails = 0
	a.compactMu.Unlock()
	// Go compact injectors (spec 2026-12-09 §6.5): re-establish
	// constraints the summary would otherwise drop, appended to the
	// compacted history's system side.
	if inj := a.compactInjection(ctx); inj != "" && len(out) > 0 && out[0].Role == messages.RoleSystem {
		out[0].Content += "\n\n" + strings.TrimRight(inj, "\n")
	}
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.PostCompact(ctx)
	}
	return out, nil
}

// SummarizeWithModel builds a compact.SummaryWriter from a chat model. The
// summary streams, as the conversation does: compaction then depends on the
// one transport the run itself depends on (a non-streaming call is a second
// path on every provider and gateway, and a long one is a request that
// stays silent until it completes).
func SummarizeWithModel(m language.ChatModel) compact.SummaryWriter {
	return func(ctx context.Context, msgs []messages.Message) (string, error) {
		prompt := "Summarize this conversation concisely, preserving key facts, decisions, and any pending work:\n\n" + messages.BufferString(msgs)
		reply, err := streamMessage(ctx, m, []messages.Message{messages.Human(prompt)})
		if err != nil {
			return "", err
		}
		return reply.Content, nil
	}
}

// RunStopHooks runs Stop hooks, returning feedback and whether continuation
// was blocked (a hook exited 2).
func (a *Agent) RunStopHooks(ctx context.Context, reason string) (string, bool, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return a.runStopGates(ctx), a.runStopGates(ctx) != "", nil
	}
	feedback, blocked, err := h.Stop(ctx, reason)
	if err != nil || blocked {
		return feedback, blocked, err
	}
	// Go gates run after the shell hooks; the first reason wins.
	if reason := a.runStopGates(ctx); reason != "" {
		return reason, true, nil
	}
	return feedback, blocked, err
}

// RunUserPromptSubmit runs UserPromptSubmit hooks, returning injected context.
func (a *Agent) RunUserPromptSubmit(ctx context.Context, prompt string) (string, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.UserPromptSubmit(ctx, prompt)
}

// RunSessionStart runs SessionStart hooks, returning feedback.
func (a *Agent) RunSessionStart(ctx context.Context) (string, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.SessionStart(ctx)
}

// RunSessionEnd runs SessionEnd hooks (session teardown: exit, EOF, or
// one-shot completion). Best-effort; the returned error is usually only
// logged by the caller.
func (a *Agent) RunSessionEnd(ctx context.Context, reason string) error {
	h := a.hooksFor(ctx)
	if h == nil {
		return nil
	}
	_, err := h.SessionEnd(ctx, reason)
	return err
}

// runSubagentStart runs SubagentStart hooks when a Task subagent spawns
// (name is the resolved subagent name/type).
func (a *Agent) runSubagentStart(ctx context.Context, name string) (string, error) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", nil
	}
	return h.SubagentStart(ctx, name)
}

// runSubagentStop runs SubagentStop hooks when a Task subagent finishes,
// returning the feedback and whether a hook exited 2. There is no re-run
// loop: the blocked flag is informational, and the caller appends the
// feedback to the subagent report instead (documented divergence from
// Claude Code's continue-the-subagent semantics). A failing hook never
// disturbs the finished task: it degrades to no feedback.
func (a *Agent) runSubagentStop(ctx context.Context, name string) (feedback string, blocked bool) {
	h := a.hooksFor(ctx)
	if h == nil {
		return "", false
	}
	feedback, blocked, err := h.SubagentStop(ctx, name)
	if err != nil {
		return "", false
	}
	return feedback, blocked
}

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
		// keeps the reply replaceable after the stream completes.
		buffered := len(a.modelHooks) > 0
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
		// Snapshot the bound model under a.mu: SetModel and tool refreshes
		// swap it concurrently (settings API, plugin toggles).
		a.mu.Lock()
		bound := a.boundModel
		a.mu.Unlock()
		stream, err := bound.Stream(ctx, msgs)
		if err != nil {
			return nil, err
		}
		defer func() { _ = stream.Close() }()

		var full messages.Message
		var specIDs []string
		for {
			chunk, ok, err := stream.Next(ctx)
			if err != nil {
				return nil, err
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
			if text := TextDelta(chunk); text != "" && emit != nil && !buffered {
				emit(text)
			}
			if r := ReasoningDeltaText(chunk); r != "" && emit != nil {
				emit(ReasoningDelta{Text: r})
			}
			MergeStreamChunks(&full, chunk)
			// Slice-only streaming (langchain v0.16.0) never emits assembled
			// calls, so dispatch from the merged ToolCalls: a call is ready
			// once its accumulated args parse (Args non-nil). Buffered mode
			// (model hooks installed) holds tool calls for the tools node:
			// AfterModel may replace the whole reply.
			for _, tc := range full.ToolCalls {
				if buffered || tc.ID == "" || tc.Args == nil {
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
		// The stream is done: strip the fragment accumulator blocks before
		// the reply leaves the node.
		FinishToolCallMerge(&full)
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
		// Session usage accounting (cost tracking): fold this
		// call's reported tokens into the running totals for /cost.
		a.usage.recordUsage(full.UsageMetadata)
		if a.obs != nil {
			a.obs.LogUsage(a.CurrentModelName(), full.UsageMetadata)
		}
		// PostSampling hooks analyze the response asynchronously
		// (post-sampling evaluators); detached from the stream ctx so
		// graph teardown does not kill an in-flight analysis.
		if h := a.hooksFor(ctx); h != nil && (full.Content != "" || len(full.ToolCalls) > 0) {
			resp := full.Content
			go func() { _ = h.PostSampling(context.WithoutCancel(ctx), resp) }()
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
			res := a.execute(tctx, call.Name, call.Args)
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
	// (desktop notifiers and the like); their output is not injected.
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.Notification(ctx, "permission required: "+call.Name)
	}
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
