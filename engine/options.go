// options.go defines Options, the engine's session-plane configuration
// (model, permissions, limits, memory, logging) and the With* option
// constructors that populate it.

package engine

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
)

// Options configures one headless assembly. The zero value is the CLI's
// default posture with headless-safe interrupt handling (everything
// denied). The grouped structs (ModelSpec, PermissionSpec, LimitsSpec,
// InterruptSpec, MemorySpec, StorageSpec, LogSpec) are defined ONCE and
// embedded here — AgentSpec (spec.go) uses the same groups, so the two
// syntaxes cannot drift.
type Options struct {
	// Model names the model: provider strings + key/URL, or a host-owned
	// ChatModel instance (provider strings then only label prompts and
	// build the fallback).
	Model ModelSpec

	// Prompt supplies the system prompt per turn (nil = DefaultPrompt,
	// the harness build). See prompt.go.
	Prompt SystemPrompt

	// Generation parameters (per model call).
	MaxTokens      int
	ThinkingBudget int
	Temperature    float64

	// Tools is the flat tool composition (spec §1): builtin references
	// (Use/UseBuiltin) and host tools (HostTool, declared category) in one
	// ordered list. Nil keeps the CLI posture (the whole default layer +
	// the integration layer); a non-nil list is the entire builtin+host
	// assembly.
	Tools        []ToolDecl
	ToolRegistry *tools.Registry
	// NoBuiltinTools drops the builtin layer: a nil or empty Tools list
	// compiles to the empty host-only registry instead of the CLI posture
	// (WithoutBuiltinTools — the explicit opt-out for hosts whose dynamic
	// tool list must never silently restore the builtins).
	NoBuiltinTools bool

	// MCPServers lists MCP servers as name=command or name=http(s)://endpoint.
	MCPServers []string

	// Permission is the mode, host rules, and the command policy — the
	// three knobs the permission chain consumes.
	Permission PermissionSpec

	// Limits caps the run. Only the fields below are enforced today; the
	// time-based controls (WallClock, IdleTimeout, GracePeriod) join with
	// the governance batch.
	Limits LimitsSpec

	// Interrupts selects the pause posture (the ctx-bearing handler).
	Interrupts InterruptSpec

	// Memory wires the factual-memory engine (nil = embedded default;
	// Disabled turns the subsystem off).
	Memory MemorySpec

	// Storage wires the graph checkpointer (nil = the in-process
	// MemorySaver).
	Storage StorageSpec

	// Logging redirects the embedded agent's logs (silent by default).
	Logging LogSpec

	// Scalars.
	Workdir              string
	CheckpointDir        string
	Sandbox              string
	SandboxAPIKey        string
	AutoCompactThreshold int
	AutoCompactDisabled  bool
	Settings             settings.Source
	Plugins              []Plugin
	Telemetry            []TelemetrySink
	// Middlewares are agent middleware in the fork's vocabulary
	// (WrapModelCall/WrapToolCall and friends), executed by the engine's
	// own nodes. Registration order is execution order for the outermost
	// wrap; plugin-contributed middleware joins after these.
	Middlewares []any

	// ConfigRoot re-roots every host-level path under the given directory
	// instead of the OS home (server-embedder isolation; host imports
	// off). WithoutHostImports drops the host layers entirely.
	ConfigRoot    string
	NoHostImports bool
	// MCPServerSpecs is the structured MCP server list (transport,
	// command/args/env, url/headers) — superset of the MCPServers strings.
	MCPServerSpecs []agentbuild.MCPServerSpec
	// A2A is the agent's delegation capability: the executor and discovery
	// cards behind the delegate/list_agents/get_agent_card tool family.
	// Usually a late-bound shell at build time (WithAgent2Agent) that the
	// host fills once its runtime halves exist. Nil = no A2A face.
	A2A *a2a.Capability
	// StreamDeltas installs the delta tap: streamed text/thinking
	// increments surface as EventModelDelta/EventReasoningDelta (refinement
	// — the full assistant message event still follows). Off by default.
	StreamDeltas bool
	// Stateless turns (Corpit's shape): every turn runs on its own prompt
	// alone — the session accumulates no transcript.
	Stateless bool
	// ThreadID rekeys the session onto a prior identity (rehydration:
	// checkpoint state and PendingInterrupts key on it). Empty mints a new
	// one.
	ThreadID string
	// SeedTranscript is the session's opening history (WithTranscript) in
	// the internal message shape (converted from the public Message).
	SeedTranscript []messages.Message
}

// ModelSpec names the model: provider strings + key/URL, or a host-owned
// ChatModel instance (the instance wins; the strings then only label
// prompts and build the fallback). The host owns the instance (custom
// transport, wrapper chain, its own provider build).
type ModelSpec struct {
	Name          string
	Provider      string
	APIKey        string
	BaseURL       string
	FallbackModel string
	Model         language.ChatModel
}

// PermissionSpec is the mode, host rules, and the command policy. Rules
// are the same allow/deny/ask strings the settings plane loads, merged
// ahead of them (host entries win first-match within a list; the global
// deny > ask > allow precedence is unchanged).
type PermissionSpec struct {
	Mode          config.PermissionMode
	Rules         permissions.Rules
	AllowCommands []string
	DenyCommands  []string
}

// LimitsSpec is the run-limit family the engine enforces: turn count,
// model-call rounds (compiled to supersteps via the exported
// SuperstepsPerRound factor), and the output-token budget (the turn's
// cumulative cap, NOT the per-call MaxTokens). These are run limits, not
// a budget — there is deliberately no cost cap (see the spec's
// Non-goals). The time-based controls (WallClock, IdleTimeout,
// GracePeriod) land with the governance batch.
type LimitsSpec struct {
	MaxTurns          int           // 0 = the engine's default cap
	MaxToolRounds     int           // 0 = the default graph recursion limit
	OutputTokenBudget int           // 0 = uncapped (runner.TokenBudget, now exposed)
	WallClock         time.Duration // hard age of one turn; 0 = uncapped
	IdleTimeout       time.Duration // quiet-time cutoff (no streamed activity); 0 = uncapped
}

// InterruptSpec selects the pause posture: Handler resolves pauses
// synchronously with the run's ctx (cancellation observable), or the
// deferred posture parks each pause for Session.Resume — never both.
type InterruptSpec struct {
	Handler  InterruptHandler
	Deferred bool
}

// InterruptHandler answers one pause. The ctx is the run's context. The
// returned value is the graph resume value — see the package docs for
// the per-kind answer conventions.
type InterruptHandler func(ctx context.Context, i Interrupt) (any, error)

// MemorySpec: nil Engine = the embedded in-memory default; Disabled
// turns the memory subsystem off entirely.
type MemorySpec struct {
	Engine   memory.Engine
	Disabled bool
}

// StorageSpec: nil Saver = the in-process MemorySaver.
type StorageSpec struct {
	Saver lgcheckpoint.Saver
}

// LogSpec mirrors the log plumbing: Output nil = silent; Level "" = "error".
type LogSpec struct {
	Output io.Writer
	Level  string
}

// Option mutates Options (functional-option style).
type Option func(*Options)

func WithModel(v string) Option                 { return func(o *Options) { o.Model.Name = v } }
func WithProvider(v string) Option              { return func(o *Options) { o.Model.Provider = v } }
func WithAPIKey(v string) Option                { return func(o *Options) { o.Model.APIKey = v } }
func WithBaseURL(v string) Option               { return func(o *Options) { o.Model.BaseURL = v } }
func WithFallbackModel(v string) Option         { return func(o *Options) { o.Model.FallbackModel = v } }
func WithChatModel(m language.ChatModel) Option { return func(o *Options) { o.Model.Model = m } }
func WithWorkdir(v string) Option               { return func(o *Options) { o.Workdir = v } }
func WithTemperature(v float64) Option          { return func(o *Options) { o.Temperature = v } }
func WithMaxTokens(v int) Option                { return func(o *Options) { o.MaxTokens = v } }
func WithThinkingBudget(v int) Option           { return func(o *Options) { o.ThinkingBudget = v } }

// WithSystemPrompt appends to the harness prompt (compiles to
// AppendTo(DefaultPrompt{}, v) — today's semantics).
func WithSystemPrompt(v string) Option {
	return func(o *Options) { o.Prompt = AppendTo(DefaultPrompt{}, v) }
}

// WithSystemPromptFrom installs a SystemPrompt implementation verbatim —
// the interface override (StaticPrompt, host implementations). The name
// is deliberately distinct from WithSystemPrompt because the semantics
// differ (interface override vs append).
func WithSystemPromptFrom(p SystemPrompt) Option { return func(o *Options) { o.Prompt = p } }

func WithPermissionMode(v string) Option {
	return func(o *Options) { o.Permission.Mode = config.PermissionMode(v) }
}
func WithAllowCommands(v ...string) Option {
	return func(o *Options) { o.Permission.AllowCommands = v }
}
func WithDenyCommands(v ...string) Option {
	return func(o *Options) { o.Permission.DenyCommands = v }
}
func WithPermissionRules(r permissions.Rules) Option {
	return func(o *Options) { o.Permission.Rules = r }
}
func WithMaxTurns(v int) Option                   { return func(o *Options) { o.Limits.MaxTurns = v } }
func WithMaxToolRounds(v int) Option              { return func(o *Options) { o.Limits.MaxToolRounds = v } }
func WithOutputTokenBudget(v int) Option          { return func(o *Options) { o.Limits.OutputTokenBudget = v } }
func WithWallClockTimeout(d time.Duration) Option { return func(o *Options) { o.Limits.WallClock = d } }
func WithIdleTimeout(d time.Duration) Option      { return func(o *Options) { o.Limits.IdleTimeout = d } }
func WithMCPServers(v ...string) Option           { return func(o *Options) { o.MCPServers = v } }
func WithCheckpointDir(v string) Option           { return func(o *Options) { o.CheckpointDir = v } }
func WithAutoCompact(tokens int) Option           { return func(o *Options) { o.AutoCompactThreshold = tokens } }
func WithoutAutoCompact() Option                  { return func(o *Options) { o.AutoCompactDisabled = true } }

// WithInterruptHandler installs the ctx-bearing pause handler (one named
// contract at the assembly level and per turn).
func WithInterruptHandler(h InterruptHandler) Option {
	return func(o *Options) { o.Interrupts.Handler = h }
}

// WithDeferredInterrupts parks each pause instead of resolving it: the
// EventInterrupt lands on the Ask stream, and Session.Resume answers it
// (spec §5.3).
func WithDeferredInterrupts() Option {
	return func(o *Options) { o.Interrupts.Deferred = true }
}

func WithPlugins(ps ...Plugin) Option {
	return func(o *Options) { o.Plugins = append(o.Plugins, ps...) }
}
func WithTelemetry(s ...TelemetrySink) Option {
	return func(o *Options) { o.Telemetry = append(o.Telemetry, s...) }
}

// WithMiddleware appends agent middleware (WrapModelCall/WrapToolCall and
// friends, the fork's langchain/agents vocabulary) to the engine's loop —
// registration order is execution order for the outermost wrap, mirroring
// the fork's WithAgentMiddleware.
func WithMiddleware(mw ...any) Option {
	return func(o *Options) { o.Middlewares = append(o.Middlewares, mw...) }
}
func WithLogOutput(w io.Writer) Option { return func(o *Options) { o.Logging.Output = w } }
func WithLogLevel(l string) Option     { return func(o *Options) { o.Logging.Level = l } }
func WithSandbox(endpoint, apiKey string) Option {
	return func(o *Options) { o.Sandbox, o.SandboxAPIKey = endpoint, apiKey }
}

// WithTools is the flat tool composition (host tools + builtin refs
// mixed; the whole assembled list). It replaced the v0.1 append-only
// meaning (bare coretools.Tool after the builtins) — bare tools migrate
// to HostTool(t, cat).
func WithTools(ts ...ToolDecl) Option { return func(o *Options) { o.Tools = ts } }

// WithoutBuiltinTools drops the builtin layer: the registry carries only
// host tools (the integration layer — MCP, plugins — stays governed by its
// own options). The explicit opt-out kills the nil-vs-empty ambiguity of
// WithTools: an empty dynamic list stays empty instead of restoring the
// CLI builtin set (issue #1 item 1).
func WithoutBuiltinTools() Option { return func(o *Options) { o.NoBuiltinTools = true } }
func WithToolRegistry(reg *tools.Registry) Option {
	return func(o *Options) { o.ToolRegistry = reg }
}
func WithoutMemory() Option { return func(o *Options) { o.Memory.Disabled = true } }
func WithMemoryEngine(e memory.Engine) Option {
	return func(o *Options) {
		if e == nil {
			o.Memory.Disabled = true
			return
		}
		o.Memory.Engine = e
	}
}
func WithCheckpointSaver(s lgcheckpoint.Saver) Option {
	return func(o *Options) { o.Storage.Saver = s }
}
func WithSettingsStore(src settings.Source) Option {
	return func(o *Options) { o.Settings = src }
}

// WithConfigRoot derives every host-level path (settings, skills,
// agents, managed layer, mcp.json, hooks, plugins) under dir — the
// multi-agent server posture; the OS home is untouched and the claudeenv
// host imports are off.
func WithConfigRoot(dir string) Option { return func(o *Options) { o.ConfigRoot = dir } }

// WithoutHostImports drops the host-level layers entirely (only
// workdir-scoped layers remain) and skips the claudeenv import pipeline.
func WithoutHostImports() Option { return func(o *Options) { o.NoHostImports = true } }

// WithMCPServerSpecs connects structured MCP server specs (transport,
// command/args/env or url/headers) — the superset of WithMCPServers.
func WithMCPServerSpecs(specs ...agentbuild.MCPServerSpec) Option {
	return func(o *Options) { o.MCPServerSpecs = specs }
}

// WithStatelessTurns: every turn sees only its own prompt; the session
// accumulates no transcript (Corpit's per-request shape).
func WithStatelessTurns() Option { return func(o *Options) { o.Stateless = true } }

// WithAgent2Agent attaches the A2A delegation capability: the
// delegate/list_agents/get_agent_card tool family bound to the capability's
// executor and discovery cards. The capability is usually an empty shell at
// build time; the host Stores the runtime halves (an in-process executor,
// or a wire one from the partners battery) once they exist. The transport
// is a fact of what gets stored, not a mode declared here.
func WithAgent2Agent(cap *a2a.Capability) Option { return func(o *Options) { o.A2A = cap } }

// WithStreamDeltas installs the delta tap: token-level text and thinking
// increments stream as model_delta/reasoning_delta events (spec §4.2).
func WithStreamDeltas() Option { return func(o *Options) { o.StreamDeltas = true } }

// WithThreadID rekeys the session onto a prior identity — rehydration
// (checkpoint state keys on it; pair with WithCheckpointSaver).
func WithThreadID(id string) Option { return func(o *Options) { o.ThreadID = id } }

// WithTranscript seeds the session's history from a prior Transcript()
// export — the DB round-trip (Sentia's shape). Reconstructs assistant,
// tool-result, and human messages.
func WithTranscript(msgs []Message) Option {
	return func(o *Options) {
		o.SeedTranscript = messagesFromPublic(msgs)
	}
}

// buildOptions translates into the composition-root options. LogLevel is
// pinned to error: an embedded agent must not spam the host process (the
// logger itself is redirected by logFor, not by this field).
func (o Options) buildOptions(prompt string) (agentbuild.Options, error) {
	if o.Model.Model == nil && (o.Model.Provider == "" || o.Model.Name == "") {
		return agentbuild.Options{}, fmt.Errorf("engine: provider and model are required — name them explicitly or install a preset (WithModelSpec(engine.DefaultAnthropic) / engine.DefaultOpenAI)")
	}
	var sandbox *executor.SandboxConfig
	if o.Sandbox != "" {
		sandbox = &executor.SandboxConfig{Endpoint: o.Sandbox, APIKey: o.SandboxAPIKey}
	}
	// The composition root's tri-state: a pinned number, 0 off, or the
	// derived threshold (the zero value here, unlike the CLI flag's).
	compactLimit := agent.AutoCompactThreshold
	switch {
	case o.AutoCompactDisabled:
		compactLimit = 0
	case o.AutoCompactThreshold > 0:
		compactLimit = o.AutoCompactThreshold
	}
	opts := agentbuild.NewOptions()
	opts.Prompt, opts.Model, opts.Provider, opts.APIKey = prompt, o.Model.Name, o.Model.Provider, o.Model.APIKey
	opts.BaseURL, opts.MaxTokens, opts.ThinkingBudget, opts.Temperature = o.Model.BaseURL, o.MaxTokens, o.ThinkingBudget, o.Temperature
	opts.Mode, opts.Workdir, opts.LogLevel = string(o.Permission.Mode), o.Workdir, "error"
	opts.MCPServers, opts.FallbackModel, opts.CheckpointDir = o.MCPServers, o.Model.FallbackModel, o.CheckpointDir
	opts.AllowCommands, opts.DenyCommands, opts.MaxTurns = o.Permission.AllowCommands, o.Permission.DenyCommands, o.Limits.MaxTurns
	opts.MaxToolRounds = o.Limits.MaxToolRounds
	opts.CompactLimit = compactLimit
	opts.ToolGuards, opts.ModelHooks, opts.ModelWrappers = toolGuardsOf(o.Plugins), modelHooksOf(o.Plugins), modelWrappersOf(o.Plugins)
	opts.StopGates, opts.CompactInjectors = stopGatesOf(o.Plugins), compactInjectorsOf(o.Plugins)
	// Agent-side Go lifecycle observers (the PostSampling / SubagentStart-
	// Stop / Notification shell-hook twins) ride the same extraction path
	// as the guards: plugins opt in by implementing the capability.
	opts.ResponseObservers = responseObserversOf(o.Plugins)
	opts.SubagentObservers = subagentLifecycleObserversOf(o.Plugins)
	opts.NotificationObservers = notificationObserversOf(o.Plugins)
	opts.Middlewares = append(append([]any(nil), o.Middlewares...), middlewaresOf(o.Plugins)...)
	if o.StreamDeltas {
		// Innermost: closest to the provider, after any host wrappers.
		opts.ModelWrappers = append(opts.ModelWrappers, deltaTapWrapper{})
	}
	plan, err := toolPlanFor(o.NoBuiltinTools, o.Tools)
	if err != nil {
		return opts, err
	}
	opts.ToolPlan, opts.ToolRegistry, opts.Rules = plan, o.ToolRegistry, o.Permission.Rules
	opts.ConfigRoot, opts.NoHostImports = o.ConfigRoot, o.NoHostImports
	opts.MCPServerSpecs = o.MCPServerSpecs
	opts.A2A = o.A2A
	opts.ChatModel, opts.DisableMemory = o.Model.Model, o.Memory.Disabled
	opts.MemoryEngine = o.Memory.Engine
	opts.CheckpointSaver = o.Storage.Saver
	opts.Settings = o.Settings
	opts.Sandbox = sandbox
	// The prompt seam: an AppendTo(DefaultPrompt, extra) keeps the cached
	// harness build via ExtraSystemPrompt; anything else (StaticPrompt,
	// host implementations) takes the verbatim, uncached override.
	if ap, ok := o.Prompt.(appendedPrompt); ok {
		if _, isDefault := ap.base.(DefaultPrompt); isDefault {
			opts.ExtraPrompt = ap.extra
			return opts, nil
		}
	}
	if o.Prompt != nil {
		p := o.Prompt
		opts.PromptOverride = func(ctx context.Context, ws, model string) string {
			return p.ForTurn(ctx, PromptRequest{Workdir: ws, Model: model, Turn: agent.PromptTurnFrom(ctx)})
		}
	}
	return opts, nil
}

// DefaultAnthropic and DefaultOpenAI are the built-in model presets: the
// harness's standard provider, its current default model, and the
// partner's own SDK base URL (empty BaseURL). The model choice is
// EXPLICIT by contract — no default provider, no model-name inference —
// so a host either names provider and model outright or installs a
// preset and adds the key:
//
//	engine.NewSession(ctx, engine.WithModelSpec(engine.DefaultAnthropic),
//		engine.WithAPIKey(k))
var (
	DefaultAnthropic = ModelSpec{
		Provider: "anthropic",
		Name:     config.ProviderDefaultModel("anthropic"),
	}
	DefaultOpenAI = ModelSpec{
		Provider: "openai",
		Name:     config.ProviderDefaultModel("openai"),
	}
)

// WithModelSpec installs a whole preset (DefaultAnthropic, DefaultOpenAI,
// or a host's own provider × model × base-url × key combination).
func WithModelSpec(m ModelSpec) Option { return func(o *Options) { o.Model = m } }
