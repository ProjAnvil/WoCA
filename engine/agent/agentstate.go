// agentstate.go is the Agent type's state surface: the per-session
// policy/mode/todos/skills accessors the harness shells (TUI, serve, SDK)
// read and write while the run loop (agentrun.go) executes.

package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
	"github.com/projanvil/woca/engine/agents"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/model"
	"github.com/projanvil/woca/engine/obslog"
	"github.com/projanvil/woca/engine/runws"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
)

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
