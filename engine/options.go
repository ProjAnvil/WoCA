package engine

import (
	"io"

	"github.com/projanvil/langchain-golang/core/language"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/internal/agent"
	"github.com/projanvil/woca/internal/agentbuild"
	"github.com/projanvil/woca/internal/memory"
	"github.com/projanvil/woca/internal/platform/executor"
	"github.com/projanvil/woca/internal/settings"
)

// Options configures one headless run. The zero value is the CLI's default
// posture with headless-safe interrupt handling (everything denied).
type Options struct {
	Model          string
	Provider       string // anthropic | openai | glm | deepseek
	APIKey         string
	BaseURL        string
	Workdir        string
	ExtraPrompt    string // appended to the system prompt
	PermissionMode string // default | acceptEdits | bypassPermissions | readOnly | plan
	MaxTurns       int
	MaxTokens      int
	ThinkingBudget int
	Temperature    float64
	MCPServers     []string // name=command or name=http(s)://endpoint
	AllowCommands  []string
	DenyCommands   []string
	FallbackModel  string
	CheckpointDir  string
	// DisableMemory turns the memory subsystem off entirely — no embedded
	// in-memory default, no KV fallback (see WithoutMemory).
	DisableMemory bool
	// CheckpointSaver, when set, is the graph checkpointer verbatim (nil
	// keeps the in-process MemorySaver).
	CheckpointSaver lgcheckpoint.Saver
	// MemoryEngine, when set, is the memory engine verbatim (nil keeps the
	// embedded in-memory default; WithMemoryEngine(nil) disables).
	MemoryEngine memory.Engine
	// Settings is the settings source (nil = the none posture).
	Settings settings.Source
	// ChatModel, when set, becomes the agent's model verbatim — the
	// provider strings above then only label prompts and build the fallback.
	// The host owns the instance (custom transport, wrapper chain, its own
	// provider build).
	ChatModel language.ChatModel
	// AutoCompactThreshold pins the token-estimate threshold for context
	// compaction; 0 (the default) derives it from the model's context
	// window, the CLI's default posture.
	AutoCompactThreshold int
	// AutoCompactDisabled turns auto-compaction off (reactive compaction
	// after a prompt-too-long rejection still applies).
	AutoCompactDisabled bool
	// OnInterrupt overrides the headless default (deny everything). The
	// returned value is the graph resume value — see package docs.
	OnInterrupt func(Interrupt) (any, error)
	// Plugins are processing plugins (see Plugin), injected at
	// construction and observe-only today: EventPlugins receive the run
	// lifecycle in stream order.
	Plugins []Plugin
	// Telemetry sinks receive harness spans (LLM calls, tool invocations,
	// skill loads) — see TelemetrySink. Installed process-wide, deduped by
	// identity; a host typically installs once and reuses across queries.
	Telemetry []TelemetrySink
	// LogOutput redirects the embedded agent's logs (silent by default).
	LogOutput io.Writer
	// LogLevel names a zerolog level ("debug", "info", "warn", "error");
	// empty is "error".
	LogLevel string
	// Sandbox, when set, routes every process side effect (shell and file
	// tools, hooks, MCP stdio servers, plugin runtimes) through the remote
	// sandbox executor at endpoint instead of the host.
	Sandbox string
	// SandboxAPIKey authenticates the sandbox executor (optional).
	SandboxAPIKey string
	// ExtraTools appends host tools to the agent's toolset after the built-in,
	// MCP, and plugin tools (the same slot the servefront form fills with the
	// scheduled-task tool). Repeat calls accumulate.
	ExtraTools []coretools.Tool
}

// Option mutates Options (functional-option style).
type Option func(*Options)

func WithModel(v string) Option            { return func(o *Options) { o.Model = v } }
func WithProvider(v string) Option         { return func(o *Options) { o.Provider = v } }
func WithAPIKey(v string) Option           { return func(o *Options) { o.APIKey = v } }
func WithBaseURL(v string) Option          { return func(o *Options) { o.BaseURL = v } }
func WithWorkdir(v string) Option          { return func(o *Options) { o.Workdir = v } }
func WithSystemPrompt(v string) Option     { return func(o *Options) { o.ExtraPrompt = v } }
func WithPermissionMode(v string) Option   { return func(o *Options) { o.PermissionMode = v } }
func WithMaxTurns(v int) Option            { return func(o *Options) { o.MaxTurns = v } }
func WithMaxTokens(v int) Option           { return func(o *Options) { o.MaxTokens = v } }
func WithThinkingBudget(v int) Option      { return func(o *Options) { o.ThinkingBudget = v } }
func WithTemperature(v float64) Option     { return func(o *Options) { o.Temperature = v } }
func WithMCPServers(v ...string) Option    { return func(o *Options) { o.MCPServers = v } }
func WithAllowCommands(v ...string) Option { return func(o *Options) { o.AllowCommands = v } }
func WithDenyCommands(v ...string) Option  { return func(o *Options) { o.DenyCommands = v } }
func WithFallbackModel(v string) Option    { return func(o *Options) { o.FallbackModel = v } }
func WithCheckpointDir(v string) Option    { return func(o *Options) { o.CheckpointDir = v } }
func WithAutoCompact(tokens int) Option    { return func(o *Options) { o.AutoCompactThreshold = tokens } }
func WithoutAutoCompact() Option           { return func(o *Options) { o.AutoCompactDisabled = true } }
func WithInterruptHandler(f func(Interrupt) (any, error)) Option {
	return func(o *Options) { o.OnInterrupt = f }
}
func WithPlugins(ps ...Plugin) Option {
	return func(o *Options) { o.Plugins = append(o.Plugins, ps...) }
}
func WithTelemetry(s ...TelemetrySink) Option {
	return func(o *Options) { o.Telemetry = append(o.Telemetry, s...) }
}
func WithLogOutput(w io.Writer) Option { return func(o *Options) { o.LogOutput = w } }
func WithLogLevel(l string) Option     { return func(o *Options) { o.LogLevel = l } }
func WithSandbox(endpoint, apiKey string) Option {
	return func(o *Options) { o.Sandbox, o.SandboxAPIKey = endpoint, apiKey }
}
func WithTools(ts ...coretools.Tool) Option {
	return func(o *Options) { o.ExtraTools = append(o.ExtraTools, ts...) }
}
func WithChatModel(m language.ChatModel) Option { return func(o *Options) { o.ChatModel = m } }
func WithoutMemory() Option                     { return func(o *Options) { o.DisableMemory = true } }
func WithCheckpointSaver(s lgcheckpoint.Saver) Option {
	return func(o *Options) { o.CheckpointSaver = s }
}
func WithMemoryEngine(e memory.Engine) Option {
	return func(o *Options) {
		if e == nil {
			o.DisableMemory = true
			return
		}
		o.MemoryEngine = e
	}
}
func WithSettingsStore(src settings.Source) Option {
	return func(o *Options) { o.Settings = src }
}

// buildOptions translates into the composition-root options. LogLevel is
// pinned to error: an embedded agent must not spam the host process (the
// logger itself is redirected by logFor, not by this field).
func (o Options) buildOptions(prompt string) agentbuild.Options {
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
	opts.Prompt, opts.Model, opts.Provider, opts.APIKey = prompt, o.Model, o.Provider, o.APIKey
	opts.BaseURL, opts.MaxTokens, opts.ThinkingBudget, opts.Temperature = o.BaseURL, o.MaxTokens, o.ThinkingBudget, o.Temperature
	opts.Mode, opts.Workdir, opts.ExtraPrompt, opts.LogLevel = o.PermissionMode, o.Workdir, o.ExtraPrompt, "error"
	opts.MCPServers, opts.FallbackModel, opts.CheckpointDir = o.MCPServers, o.FallbackModel, o.CheckpointDir
	opts.AllowCommands, opts.DenyCommands, opts.MaxTurns = o.AllowCommands, o.DenyCommands, o.MaxTurns
	opts.CompactLimit = compactLimit
	opts.ToolGuards, opts.ModelHooks, opts.ModelWrappers = toolGuardsOf(o.Plugins), modelHooksOf(o.Plugins), modelWrappersOf(o.Plugins)
	opts.ExtraTools = o.ExtraTools
	opts.ChatModel, opts.DisableMemory = o.ChatModel, o.DisableMemory
	opts.CheckpointSaver, opts.MemoryEngine, opts.Settings = o.CheckpointSaver, o.MemoryEngine, o.Settings
	opts.Sandbox = sandbox
	return opts
}
