// Package agentbuild is the composition root shared by every entry point
// that runs the agent (the personal terminal frontends, serve, and the
// future server/worker roles): it turns command-line options into a fully
// assembled agent application — model, prompt, hooks, skills, MCP, plugins,
// storage backends — with all process side effects routed through one
// executor.Executor.
//
// Split rationale (microservices design doc §5.1/§13 Phase 0): subcommand
// groups import only what they need, so future cmd/ entries can assemble
// smaller binaries (the server roles never link the terminal frontends, and
// only UI-serving entries link the embedded SPA).

package agentbuild

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/spf13/pflag"

	"github.com/projanvil/langchain-golang/core/language"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
)

// Options carries the agent configuration shared by every frontend. The
// fields are written by RegisterFlags from the root command's persistent
// flags.
type Options struct {
	Prompt           string
	Model            string
	Provider         string
	APIKey           string
	BaseURL          string
	MaxTokens        int
	ThinkingBudget   int
	OutputFormat     string
	Temperature      float64
	Mode             string
	SkipPerms        bool
	AcceptEdits      bool
	ReadOnly         bool
	Plan             bool
	Workdir          string
	ExtraPrompt      string
	Resume           string
	LogLevel         string
	CompactLimit     int
	MCPServers       []string
	FallbackModel    string
	SearchAPI        string
	SearchAPIKey     string
	CheckpointDir    string
	ResumeCheckpoint string
	ResumeValue      string
	AllowCommands    []string
	DenyCommands     []string
	MaxTurns         int
	DebugLog         bool
	// Settings is the settings source the build reads (nil = the none
	// posture: defaults, no secrets). The woca binaries' assembly layer
	// opens the wocadb-backed store and passes it here; engine hosts pass
	// their own implementation.
	Settings settings.Source
	// CheckpointSaver, when set, is the graph checkpointer verbatim (the
	// sqlite/postgres savers are built by the assembly layer).
	CheckpointSaver lgcheckpoint.Saver
	// MemoryEngine, when set, is the factual-memory engine verbatim (a
	// host-supplied implementation or one built by MemoryBuilder).
	MemoryEngine memory.Engine
	// DisableMemory turns the memory subsystem off entirely (no embedded
	// default, no KV fallback) — the engine host's explicit opt-out.
	DisableMemory bool
	// MemoryBuilder constructs a fresh memory engine from live settings —
	// RebuildMemory calls it on settings changes. The LadyM builder is
	// installed by the assembly layer; nil keeps the current engine.
	MemoryBuilder func(MemoryInput) (memory.Engine, error)
	// Sandbox, when set, routes every process side effect (shell and file
	// tools, hooks, MCP stdio servers, plugin runtimes) through the remote
	// sandbox executor instead of the host (design §8). Nil keeps the local
	// executor — the personal-edition posture. See SandboxFromEnv.
	Sandbox *executor.SandboxConfig
	// ExtraTools appends host tools to the agent's toolset after the MCP
	// and plugin tools (the same slot agent.Config.ExtraTools fills). The
	// servefront form passes the durable scheduled-task tool here.
	ExtraTools []coretools.Tool
	// A2A is the delegation capability: when set, its tool family
	// (delegate/list_agents/get_agent_card, a2a.Capability.Toolset) joins
	// the toolset alongside ExtraTools. Usually a late-bound shell.
	A2A *a2a.Capability
	// ToolPlan, when set, overrides the default toolset assembly (spec
	// 2026-12-09 §1): the registry's builtin selection, host tools with
	// declared permission categories, and post-assembly exclusions. Nil is
	// the CLI posture (full default layer, no host entries).
	ToolPlan *ToolPlan
	// ToolRegistry, when set, is the registry verbatim — full host
	// ownership; ToolPlan and the default construction are skipped and
	// Close transfers to the built agent.
	ToolRegistry *tools.Registry
	// Rules, when non-empty, is the host's permission rule set merged
	// AHEAD of the settings-loaded rules (host entries win first-match in
	// a list; the global deny > ask > allow precedence is unchanged).
	Rules permissions.Rules
	// PromptOverride, when set, replaces the harness's system-prompt build
	// entirely (the engine's host SystemPrompt seam): the agent calls it
	// per run with the run ctx, workspace, and model — verbatim, uncached,
	// no harness banner, no skill manifest. ExtraSystemPrompt is ignored
	// while set. Nil keeps the sysFor build (cached per ws+model).
	PromptOverride func(ctx context.Context, workDir, model string) string
	// MaxToolRounds caps the model-call rounds per turn (kbcli's
	// MaxIterations semantics). Compiled into the graph recursion limit as
	// rounds * SuperstepsPerRound; 0 keeps the default limit.
	MaxToolRounds int
	// ConfigRoot re-roots every host-level path (settings, skills,
	// agents, managed layer, mcp.json, hooks, plugins) under the given
	// directory instead of the OS home — the server-embedder isolation
	// posture (spec §6.3). The claudeenv host imports are off under it.
	ConfigRoot string
	// NoHostImports drops the host-level layers entirely (only
	// workdir-scoped layers remain) and skips the claudeenv import
	// pipeline — the bare-embedder posture.
	NoHostImports bool
	// StopGates/CompactInjectors are the Go harness gates (spec §6.5),
	// passed through to the agent.
	StopGates        []agent.StopGateFunc
	CompactInjectors []agent.CompactInjectFunc
	// MCPServerSpecs is the structured MCP server list (transport,
	// command/args/env, url/headers) connected alongside the MCPServers
	// strings — the superset (spec 2026-12-09 §6.2).
	MCPServerSpecs []MCPServerSpec
	// ChatModel, when set, is used as the agent's model verbatim instead of
	// building one from the resolved provider config (the fallback model and
	// the max-tokens escalator still build from cfg — they need their own
	// instances). Hosts embedding the engine supply a fully configured
	// language.ChatModel here (custom transport, wrapper chain, their own
	// provider build).
	ChatModel language.ChatModel
	// ToolGuards/ModelHooks are the in-process processing plugins passed
	// through to the agent (the sdk's plugin surface). Nil keeps the
	// un-instrumented paths byte-identical.
	ToolGuards    []agent.ToolGuard
	ModelHooks    []agent.ModelHook
	ModelWrappers []agent.ModelWrapper
	// ResponseObservers/SubagentObservers/NotificationObservers are the
	// agent-side Go lifecycle observers (the PostSampling / SubagentStart-
	// Stop / Notification shell-hook twins — agent/observers.go), passed
	// through to the agent and inherited by subagents. Nil keeps the
	// emission points un-instrumented.
	ResponseObservers     []agent.ResponseObserver
	SubagentObservers     []agent.SubagentLifecycleObserver
	NotificationObservers []agent.NotificationObserver
	// Middlewares are agent middleware in the fork's vocabulary, executed
	// by the engine's own nodes (WrapModelCall/WrapToolCall wrap the model
	// and tool calls; StateSchemaContributor/ToolProvider contribute at
	// assembly). Empty keeps the loop un-instrumented.
	Middlewares []any
}

// MemoryInput is what a MemoryBuilder receives: the live settings
// snapshot, the current chat model, the secret source, and the workspace.
type MemoryInput struct {
	Settings  settings.Settings
	ChatModel language.ChatModel
	Secrets   settings.Source
	Workdir   string
}

// SuperstepsPerRound is the documented conversion factor from model-call
// rounds to graph supersteps (the model→tools→hooks pattern): a
// MaxToolRounds of n compiles to a recursion limit of n * SuperstepsPerRound.
// Exported so hosts can reason about the cap — no hidden factor.
const SuperstepsPerRound = 4

// NewOptions returns the default posture of the composition root — the one
// RegisterFlags binds the command line to. Entry points that build Options
// programmatically (the worker, the SDK, the test labs) start from it: a
// zero-value literal is not the default posture, since the flags' unset
// values are not the zero values (the auto-compact threshold above all).
func NewOptions() Options {
	return Options{CompactLimit: agent.AutoCompactThreshold}
}

// SandboxFromEnv resolves the sandbox executor configuration from the
// environment (WOCA_SANDBOX_ENDPOINT, WOCA_SANDBOX_API_KEY,
// WOCA_SANDBOX_TIMEOUT_MS). It returns nil — the local-executor posture —
// unless an endpoint is set, so every entry point can call it
// unconditionally.
func SandboxFromEnv() *executor.SandboxConfig {
	endpoint := os.Getenv("WOCA_SANDBOX_ENDPOINT")
	if endpoint == "" {
		return nil
	}
	cfg := &executor.SandboxConfig{
		Endpoint: endpoint,
		APIKey:   os.Getenv("WOCA_SANDBOX_API_KEY"),
	}
	if ms, err := strconv.Atoi(os.Getenv("WOCA_SANDBOX_TIMEOUT_MS")); err == nil && ms > 0 {
		cfg.Timeout = time.Duration(ms) * time.Millisecond
	}
	return cfg
}

// RegisterFlags binds every option to fl. It is used for the root command's
// persistent flags so the agent configuration can be set after the
// subcommand name as well.
func RegisterFlags(fl *pflag.FlagSet, o *Options) {
	fl.StringVarP(&o.Prompt, "prompt", "p", "", "one-shot prompt; runs non-interactively and exits")
	fl.StringVar(&o.Model, "model", "", "model name (e.g. claude-sonnet-4-5, gpt-4o)")
	fl.StringVar(&o.Provider, "provider", "", "provider: anthropic or openai")
	fl.StringVar(&o.APIKey, "api-key", "", "API key (falls back to ANTHROPIC_API_KEY / OPENAI_API_KEY)")
	fl.StringVar(&o.BaseURL, "base-url", "", "provider base URL")
	fl.IntVar(&o.MaxTokens, "max-tokens", 0, "maximum output tokens")
	fl.IntVar(&o.ThinkingBudget, "thinking-budget", 0, "extended-thinking budget in tokens (0 = off; anthropic provider only, minimum 1024)")
	fl.StringVar(&o.OutputFormat, "output-format", "", "headless output format for --prompt runs: json or stream-json (default plain text)")
	fl.Float64Var(&o.Temperature, "temperature", 0, "sampling temperature")
	fl.StringVar(&o.Mode, "permission-mode", "", "default | acceptEdits | bypassPermissions | readOnly | plan")
	fl.BoolVar(&o.SkipPerms, "dangerously-skip-permissions", false, "allow all tools without prompting")
	fl.BoolVar(&o.AcceptEdits, "accept-edits", false, "auto-accept file edits; still prompt before shell commands")
	fl.BoolVar(&o.ReadOnly, "read-only", false, "deny write/shell tools")
	fl.BoolVar(&o.Plan, "plan", false, "read-only planning mode")
	fl.StringVar(&o.Workdir, "workdir", "", "working directory (default: current directory)")
	fl.StringVar(&o.ExtraPrompt, "system-prompt", "", "extra instructions appended to the system prompt")
	fl.StringVar(&o.Resume, "resume", "", "resume from a session transcript file (or \"last\")")
	fl.StringVar(&o.LogLevel, "log-level", "warn", "log level: trace | debug | info | warn | error | disabled")
	fl.IntVar(&o.CompactLimit, "auto-compact", agent.AutoCompactThreshold, "auto-compact the conversation above this token estimate (0 disables; default: 80% of the model's context window)")
	fl.StringArrayVar(&o.MCPServers, "mcp", nil, "MCP server as name=command, name=http(s)://endpoint, or name=sse+http(s)://endpoint (legacy SSE transport; repeatable)")
	fl.StringVar(&o.FallbackModel, "fallback-model", "", "fallback model name used after transient retries fail")
	fl.StringVar(&o.SearchAPI, "search-api", "", "JSON web-search API endpoint for WebSearch (with {q} placeholder)")
	fl.StringVar(&o.SearchAPIKey, "search-api-key", "", "bearer key for --search-api")
	fl.StringVar(&o.CheckpointDir, "checkpoint-dir", "", "directory to persist graph checkpoints (enables cross-process interrupt/resume)")
	fl.StringVar(&o.ResumeCheckpoint, "resume-checkpoint", "", "resume a paused run by its checkpoint thread ID (durable saver required)")
	fl.StringVar(&o.ResumeValue, "resume-value", "", "resume value for --resume-checkpoint (e.g. y/n)")
	fl.StringArrayVar(&o.AllowCommands, "allow-command", nil, "Bash command prefix to allow (repeatable); when set, only these may run")
	fl.StringArrayVar(&o.DenyCommands, "deny-command", nil, "Bash command substring to block (repeatable)")
	fl.IntVar(&o.MaxTurns, "max-turns", 0, "cap the model rounds per turn (0 = unlimited)")
	fl.BoolVar(&o.DebugLog, "debug-log", false, "enable the harness observability log (graph/state/session/message traces to ~/.woca/logs; also settable via settings debug-log)")
}
