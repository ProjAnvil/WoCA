package agentbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/langchain-golang/core/language"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/internal/agent"
	"github.com/projanvil/woca/internal/agents"
	"github.com/projanvil/woca/internal/claudeenv"
	"github.com/projanvil/woca/internal/config"
	contextx "github.com/projanvil/woca/internal/contextx"
	"github.com/projanvil/woca/internal/hooks"
	"github.com/projanvil/woca/internal/mcp"
	"github.com/projanvil/woca/internal/memory"
	"github.com/projanvil/woca/internal/obslog"
	"github.com/projanvil/woca/internal/platform/executor"
	"github.com/projanvil/woca/internal/pluginrt"
	"github.com/projanvil/woca/internal/plugins"
	"github.com/projanvil/woca/internal/prompt"
	"github.com/projanvil/woca/internal/settings"
	"github.com/projanvil/woca/internal/skills"
	"github.com/projanvil/woca/internal/store"
	"github.com/projanvil/woca/internal/tools"
	"github.com/projanvil/woca/internal/websearch"
)

// BuildAgent constructs the configured agent (model, prompt, hooks, skills,
// MCP tools, compaction, storage backends) shared by the REPL/one-shot, the
// TUI, and the web server. Provider credentials resolve in order: CLI flag →
// environment variable → settings database (API keys encrypted at rest) →
// OAuth token.
func BuildAgent(ctx context.Context, opts Options, log zerolog.Logger) (*App, error) {
	workdir := opts.Workdir
	if workdir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		workdir = wd
	}
	workdir, _ = filepath.Abs(workdir)

	mode := resolveMode(opts.Mode, opts.SkipPerms, opts.AcceptEdits, opts.ReadOnly, opts.Plan)

	// The settings source comes injected (nil = the none posture); the
	// assembly layer owns opening the wocadb-backed store, the managed
	// overlay, and the pre-build hook.
	st := opts.Settings
	if st == nil {
		st = settings.None{}
	}
	dbSettings := st.Load()

	cfg, err := resolveChatConfig(opts, dbSettings, st, mode, workdir)
	if err != nil {
		return nil, err
	}

	// A host-supplied model instance wins verbatim (the engine's provider
	// strings then only fill cfg: prompt labels, the fallback build, the
	// escalator). Everything else — fallback, escalator — still builds its
	// own instance from cfg.
	model := opts.ChatModel
	if model == nil {
		model, err = config.BuildModel(cfg)
		if err != nil {
			return nil, err
		}
	}

	// Optional fallback model for the retry/fallback router.
	var fallbackModel language.ChatModel
	if opts.FallbackModel != "" {
		fbCfg := cfg
		fbCfg.Model = opts.FallbackModel
		fbModel, err := config.BuildModel(fbCfg)
		if err != nil {
			return nil, err
		}
		fallbackModel = fbModel
	}

	// One executor backs every process side effect below (shell and file
	// tools, hooks, MCP stdio servers, plugin runtimes). The default is the
	// local implementation; the sandboxed remote implementation slots in
	// here unchanged (design doc §8) — the sandbox session is provisioned
	// once per process and destroyed at teardown.
	var teardown []func()
	// The Langfuse observability plugin (personal forms: settings →
	// plugins; enterprise forms: the config plane; env fallback otherwise)
	// chains onto the tracing default for every form that runs through
	// this composition root. Teardown flushes its batch.
	if closeLangfuse := installLangfuseSink(st, log); closeLangfuse != nil {
		teardown = append(teardown, closeLangfuse)
	}
	x := executor.Executor(executor.NewLocal())
	if opts.Sandbox != nil {
		sbx, err := executor.NewSandbox(*opts.Sandbox)
		if err != nil {
			return nil, fmt.Errorf("sandbox executor: %w", err)
		}
		x = sbx
		teardown = append(teardown, func() { _ = sbx.Close() })
		log.Info().Str("endpoint", opts.Sandbox.Endpoint).Msg("process side effects routed to the sandbox executor")
	}

	// Plugins (marketplace-level units under ~/.woca/plugins) contribute
	// skills, subagent definitions, hooks and MCP servers; the
	// disabled-plugins setting skips whole plugins (they contribute
	// nothing and report no errors). A broken plugin is skipped with its
	// error surfaced.
	pluginList, _, pluginErrs := plugins.LoadWithSkipped(plugins.DefaultRoot(), st.Load().DisabledPlugins)
	for _, perr := range pluginErrs {
		log.Warn().Err(perr).Msg("plugin skipped")
	}

	// Assemble the system prompt with collected context. The same builder
	// runs for every run workspace and the active model name (the agent
	// caches per workspace+model), so serve-mode sessions in other projects
	// get the environment section, git status and project memory files of
	// the directory they operate in, and swapping the model refreshes the
	// name in the prompt. Live settings are re-read per build so cache
	// invalidation (style change) picks them up.
	sysFor := func(ws, model string) string {
		sys := prompt.BuildWithStyle(ws, cfg.ExtraSystemPrompt, model, st.Load().OutputStyle)
		if c := contextx.Collect(ws); c != "" {
			sys += "\n\n" + c
		}
		if list := loadSkills(ws, st.Load().BuiltinSkills, pluginList, log); len(list) > 0 {
			sys += "\n\n# Available skills\n\nInvoke with the Skill tool; the list is scoped to this workspace.\n" + skillManifest(list)
		}
		return sys
	}
	sysPrompt := sysFor(cfg.WorkDir, cfg.Model)

	hookRunner := hooks.NewRunner(loadHooksConfig(workdir, pluginList), workdir, "woca",
		hooks.WithLogger(log), hooks.WithCommandRunner(hooks.ExecutorCommandRunner(x)))
	// Claude environment import (settings claude-skills / claude-mcp):
	// selected ~/.claude skills are symlinked into ~/.woca/skills (loadSkills
	// picks them up from there) and the selected global MCP servers are
	// materialized as ~/.woca/mcp.json specs connected below.
	if linked, err := claudeenv.SyncSkills(wocaRoot(), dbSettings.ClaudeSkills); err != nil {
		log.Warn().Err(err).Msg("claude skill import failed")
	} else if len(linked) > 0 {
		log.Info().Strs("skills", linked).Msg("imported claude skills via ~/.woca/skills")
	}
	skillList := loadSkills(workdir, st.Load().BuiltinSkills, pluginList, log)
	agentDefs := loadAgents(workdir, log)
	// Plugin agents keep append semantics (no layered merge); Source is
	// tagged for the /agents display.
	var pluginAgents []agents.Definition
	for _, pl := range pluginList {
		for _, d := range pl.Agents {
			d.Source = "plugin/" + pl.Manifest.Name
			agentDefs = append(agentDefs, d)
			pluginAgents = append(pluginAgents, d)
		}
	}
	// MCP servers resolve as layers: --mcp flags (highest), the workspace
	// file workDir/.woca/mcp.json (no upward walk, D5), the user
	// ~/.woca/mcp.json kept in sync with the ~/.claude import selection,
	// then the plugins' servers. Same-name servers connect once, from the
	// winning layer.
	var userSpecs []string
	if specs, err := claudeMCPStartupSpecs(wocaRoot(), dbSettings.ClaudeMCP); err != nil {
		log.Warn().Err(err).Msg("claude mcp import failed")
	} else if len(specs) > 0 {
		log.Info().Strs("servers", specs).Msg("imported claude mcp servers via ~/.woca/mcp.json")
		userSpecs = specs
	}
	wsSpecs, err := claudeenv.LoadMCPConfig(filepath.Join(workdir, ".woca"))
	if err != nil {
		log.Warn().Err(err).Msg("workspace mcp.json unreadable")
	}
	// The plugins' MCP specs form the layer below the user's own config.
	var pluginSpecs []string
	for _, pl := range pluginList {
		pluginSpecs = append(pluginSpecs, pl.MCPSpecs...)
	}
	extraTools, mcpClients := connectMCP(ctx, log, mergeMCPSpecs(opts.MCPServers, wsSpecs, userSpecs, pluginSpecs, log), st, x)

	// Built-in capability plugins (browser via pinchtab, python/pdf via uv):
	// tools register when enabled in settings; runtimes install on demand
	// from the web settings UI. They share the plugin root (~/.woca/plugins)
	// with marketplace skills/agents plugins: shared runtimes live under
	// runtimes/, per-plugin python envs under <name>/ (WOCA_PLUGIN_ROOT
	// overrides for testing).
	pluginHome := plugins.DefaultRoot()
	if env := os.Getenv("WOCA_PLUGIN_ROOT"); env != "" {
		pluginHome = env
	}
	pluginMgr := pluginrt.NewManagerWithExecutor(pluginHome, cfg.WorkDir, log, x)
	extraTools = append(extraTools, pluginMgr.Tools(dbSettings.BuiltinPlugins)...)
	extraTools = append(extraTools, opts.ExtraTools...)

	// Search telemetry. Backends fail in ways that are invisible without a
	// record — an anti-bot page looks like an empty result, and a provider stuck
	// in cooldown looks like a slow search — so every attempt is logged.
	websearch.SetEventHook(func(e websearch.Event) {
		ev := log.Debug().
			Str("provider", e.Provider).
			Str("kind", string(e.Kind)).
			Dur("latency", e.Latency).
			Int("results", e.Results)
		switch e.Kind {
		case websearch.EventRateLimited, websearch.EventFailure, websearch.EventNoBackend:
			ev = log.Warn()
			if e.Err != nil {
				ev = ev.Err(e.Err)
			}
			ev.Str("provider", e.Provider).Str("kind", string(e.Kind)).Msg("web search degraded")
			return
		}
		ev.Msg("web search")
	})

	// Web search is configured from the settings layer, not the environment:
	// the settings page is the single source of truth and edits must take
	// effect without a restart. applySearchConfig is called here for startup
	// and again from RefreshTools so a settings change lands on the next turn.
	//
	// secretOrEmpty tolerates a disabled store (--db none) so the harness
	// still comes up without a database.
	secretOrEmpty := func(name string) string {
		if st == nil {
			return ""
		}
		return st.GetSecret(name)
	}
	applySearchConfig := func() {
		loaded := dbSettings
		if st != nil {
			loaded = st.Load()
		}
		cfgSearch := websearch.ConfigFromSettings(loaded, secretOrEmpty(settings.SecretSearchCustomKey))
		cfgSearch = websearch.WithSearchAPIOverride(cfgSearch, opts.SearchAPI, opts.SearchAPIKey)
		tools.SetWebSearchConfig(cfgSearch)
	}
	applySearchConfig()

	reg := tools.NewRegistryWithExecutor(cfg.WorkDir, x)

	// Storage backends arrive injected (the sqlite/postgres constructors
	// live in the assembly layer). The checkpointer defaults to the
	// in-process MemorySaver (the agent's own fallback), and the KV
	// memoryStore defaults to the in-memory implementation for hosts that
	// wired no assembly — same embedded default as the memory engine below.
	checkpointer, memoryStore := opts.CheckpointSaver, opts.MemoryStore
	if memoryStore == nil && opts.MemoryBuilder == nil && !opts.DisableMemory {
		memoryStore = store.NewMemory()
	}

	// Factual-memory engine: a fixed host engine or the builder the
	// assembly layer installed (the LadyM engine). Startup build degrades
	// to nil on failure so the harness always comes up; settings changes
	// rebuild it live via app.RebuildMemory.
	memEngine := opts.MemoryEngine
	if memEngine == nil && opts.MemoryBuilder != nil {
		eng, err := opts.MemoryBuilder(MemoryInput{
			Settings: dbSettings, ChatModel: model, Secrets: st, Workdir: cfg.WorkDir,
		})
		if err != nil {
			log.Warn().Err(err).Msg("memory engine unavailable; continuing without memory")
		} else {
			memEngine = eng
		}
	}
	// The embedded default: a host that wired no builder (the engine form,
	// not the woca binaries' assembly) still gets a working memory
	// subsystem for the process's lifetime. A builder returning nil is an
	// explicit none (memory-engine=none) and stays off; DisableMemory opts
	// out entirely.
	if memEngine == nil && opts.MemoryBuilder == nil && !opts.DisableMemory {
		memEngine = memory.NewInMemory()
	}

	// Max-output-tokens escalation for the recovery path (an 8k→64k retry):
	// wire the escalator only when the user did not set an explicit cap, i.e.
	// only under the default-cap condition. BuildModel keeps the thinking
	// budget enabled and the cap above it when linked.
	var escalator func() (language.ChatModel, error)
	if opts.MaxTokens == 0 && dbSettings.MaxTokens == 0 {
		escCfg := cfg
		escCfg.MaxTokens = agent.EscalatedMaxTokens
		escalator = func() (language.ChatModel, error) {
			return config.BuildModel(escCfg)
		}
	}

	// Observability log (default off): the flag forces it on; otherwise the
	// persisted debug-log setting decides. The store itself gates writes, so
	// it can be toggled live from the web settings UI or /debug-log.
	obsRoot := ""
	if home, err := os.UserHomeDir(); err == nil {
		obsRoot = filepath.Join(home, ".woca", "logs")
	}
	obs := obslog.New(obsRoot, opts.DebugLog || dbSettings.DebugLog)
	if opts.DebugLog {
		// The flag forces the log on for the whole process: dynamic refreshes
		// from the settings database cannot turn it back off.
		obs.LockOpen()
	}

	a, err := agent.New(agent.Config{
		Model:           model,
		FallbackModel:   fallbackModel,
		ModelMaxRetries: 2,
		Registry:        reg,
		Exec:            x,
		SystemPrompt:    sysPrompt,
		SystemPromptFor: sysFor,
		PermissionMode:  cfg.PermissionMode,
		// Per-session permission policy (design §3.3): serve-mode sessions
		// run concurrently over this one agent, so mode/plan state lives in
		// a per-session store the runs address through their ctx; the server
		// reads it back via Agent.PolicySource (see newRunContext and
		// handleSetPermissionMode). Sessions without explicit state inherit
		// the startup mode recorded here.
		PolicySource:   agent.NewPerSessionPolicySource(cfg.PermissionMode),
		RecursionLimit: cfg.RecursionLimit,
		WorkDir:        cfg.WorkDir,
		Hooks:          hookRunner,
		ToolGuards:     opts.ToolGuards,
		ModelHooks:     opts.ModelHooks,
		ModelWrappers:  opts.ModelWrappers,
		HooksFor: func(ws string) *hooks.Runner {
			return hooks.NewRunner(loadHooksConfig(ws, pluginList), ws, "woca",
				hooks.WithLogger(log), hooks.WithCommandRunner(hooks.ExecutorCommandRunner(x)))
		},
		Skills: skillList,
		SkillsFor: func(ws string) []skills.Skill {
			return loadSkills(ws, st.Load().BuiltinSkills, pluginList, log)
		},
		ExtraTools:             extraTools,
		CompactThreshold:       opts.CompactLimit,
		SummarizerFollowsModel: true,
		Permissions:            loadPermissions(workdir),
		Agents:                 agentDefs,
		// The per-workspace loader must surface the PLUGIN agents too:
		// serve-mode sessions resolve their def set through AgentsFor, so
		// without the append a plugin's subagents never reach the @ list,
		// the Task tool's advertised agents or the model's discovery —
		// even though the child registry (defSites) includes them and an
		// explicit subagent_type call would spawn fine. A workspace's
		// own same-name definition shadows the plugin's (the workspace is
		// the higher layer everywhere else).
		AgentsFor: func(ws string) []agents.Definition {
			defs := loadAgents(ws, log)
			if len(pluginAgents) == 0 {
				return defs
			}
			own := make(map[string]bool, len(defs))
			for _, d := range defs {
				own[d.Name] = true
			}
			for _, d := range pluginAgents {
				if !own[d.Name] {
					defs = append(defs, d)
				}
			}
			return defs
		},
		CheckpointDir:      opts.CheckpointDir,
		Checkpointer:       checkpointer,
		BashPolicy:         tools.NewCommandPolicy(opts.AllowCommands, opts.DenyCommands),
		MaxTokensEscalator: escalator,
		// Tool-use summaries are a UI feature: emit them for interactive
		// sessions (REPL/TUI/serve), not for one-shot --prompt runs —
		// the non-interactive-session gate.
		EmitToolUseSummaries: opts.Prompt == "",
		// Between-turn tool refresh (stage 28): re-list MCP tools so
		// hot-added ones are usable in the next round, plus re-evaluate the
		// enabled built-in plugins (settings toggles apply live).
		RefreshTools: func(ctx context.Context) []coretools.Tool {
			// Re-read search settings every refresh so a settings-page edit
			// lands on the next turn; the router is swapped in place, so the
			// already-registered WebSearch tool picks it up.
			applySearchConfig()
			fresh := refreshMCPTools(ctx, log, mcpClients)
			return append(fresh, pluginMgr.Tools(st.Load().BuiltinPlugins)...)
		},
		// Long-term memory attachments: prefetch relevant entries per turn.
		Memory:       memoryStore,
		MemoryEngine: memEngine,
		// Live settings for the memory-engine paths (top-k, autoretain…);
		// Store.Load is nil-safe so a failed settings open keeps working.
		LoadSettings: st.Load,
		MaxTurns:     opts.MaxTurns,
		Obs:          obs,
		// Foreground-subagent concurrency cap (graph-native HITL D12): the
		// subagents.max-concurrent settings value, console-managed in
		// enterprise (the config pack's managed overlay lands in the same
		// settings store, and the settings-generation watcher rebuilds the
		// agent). Zero/unset falls back to the agent's built-in default (8).
		MaxConcurrentSubagents: dbSettings.SubagentsMaxConcurrent,
	})
	if err != nil {
		return nil, err
	}
	a.SetMemoryWorkspace(cfg.WorkDir)
	return &App{Agent: a, Cfg: cfg, Opts: opts, Settings: st, Memory: memoryStore, MemEngine: memEngine, Workdir: workdir, PluginMgr: pluginMgr, Log: log, Teardown: teardown}, nil
}

// wocaRoot returns ~/.woca (best-effort; ".woca" relative when the home
// directory can't be resolved).
func wocaRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".woca"
	}
	return filepath.Join(home, ".woca")
}

// managedSettingsPath resolves the enterprise managed-settings file: flag →
// env → /etc/woca/managed-settings.json when present.
func managedSettingsPath(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := os.Getenv("WOCA_MANAGED_SETTINGS"); v != "" {
		return v
	}
	if _, err := os.Stat("/etc/woca/managed-settings.json"); err == nil {
		return "/etc/woca/managed-settings.json"
	}
	return ""
}

// openBrowser opens url in the default browser (best-effort).
func openBrowser(url string) error {
	return openBrowserOnOS(runtime.GOOS, url, func(name string, args ...string) error {
		return exec.Command(name, args...).Start()
	})
}

func openBrowserOnOS(goos, url string, start func(string, ...string) error) error {
	switch goos {
	case "darwin":
		return start("open", url)
	case "linux":
		return start("xdg-open", url)
	case "windows":
		return start("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return fmt.Errorf("unsupported platform %q", goos)
	}
}

// DefaultOpenBrowser is the production browser opener: it shells out to the
// platform command unless WOCA_NO_BROWSER is set. WOCA_NO_BROWSER exists for
// a parent process that spawns woca and does not want a window (see
// native-client bridgeproc); it is not a test switch. Tests swap
// OpenBrowser, which keeps the child process from ever being spawned.
func DefaultOpenBrowser(url string) {
	if os.Getenv("WOCA_NO_BROWSER") == "" {
		_ = openBrowser(url)
	}
}

// OpenBrowser opens url in the default browser. It is a variable, not a
// function, so tests install a stub and no child process is ever spawned.
// Tests opt in with stubBrowserOpen; nothing else may reach the real opener.
var OpenBrowser = DefaultOpenBrowser

// resolveMode maps the permission flags to a permission mode.
func resolveMode(mode string, skipPerms, acceptEdits, readOnly, plan bool) config.PermissionMode {
	switch {
	case skipPerms:
		return config.ModeBypass
	case acceptEdits:
		return config.ModeAcceptEdits
	case readOnly:
		return config.ModeReadOnly
	case plan:
		return config.ModePlan
	}
	if mode != "" {
		return config.PermissionMode(mode)
	}
	return config.ModeDefault
}

// resolveKey resolves the provider API key in order: CLI flag → environment
// variable → settings database (encrypted) → OAuth token.
func ResolveKey(flagKey, provider string, st settings.Source) string {
	if flagKey != "" {
		return flagKey
	}
	switch provider {
	case "openai":
		if v := os.Getenv("OPENAI_API_KEY"); v != "" {
			return v
		}
		if v := st.GetSecret(settings.SecretOpenAIAPIKey); v != "" {
			return v
		}
	case "glm":
		if v := os.Getenv("GLM_API_KEY"); v != "" {
			return v
		}
		if v := st.GetSecret(settings.SecretGLMAPIKey); v != "" {
			return v
		}
	case "deepseek":
		if v := os.Getenv("DEEPSEEK_API_KEY"); v != "" {
			return v
		}
		if v := st.GetSecret(settings.SecretDeepSeekAPIKey); v != "" {
			return v
		}
	default:
		if v := os.Getenv("ANTHROPIC_API_KEY"); v != "" {
			return v
		}
		if v := st.GetSecret(settings.SecretAnthropicAPIKey); v != "" {
			return v
		}
	}
	// Fall back to the OAuth token saved by `woca login`.
	return loadOAuthAccessToken()
}

// loadOAuthAccessToken reads the access_token from ~/.woca/credentials.json.
func loadOAuthAccessToken() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".woca", "credentials.json"))
	if err != nil {
		return ""
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &tok); err != nil {
		return ""
	}
	return tok.AccessToken
}

// resolveBaseURL resolves the provider base URL in order: CLI flag →
// environment variable → settings database.
func ResolveBaseURL(flagBaseURL, provider string, dbSettings settings.Settings) string {
	if flagBaseURL != "" {
		return flagBaseURL
	}
	switch provider {
	case "openai":
		if v := os.Getenv("OPENAI_BASE_URL"); v != "" {
			return v
		}
		return dbSettings.OpenAIBaseURL
	case "glm":
		if v := os.Getenv("GLM_BASE_URL"); v != "" {
			return v
		}
		if v := dbSettings.GLMBaseURL; v != "" {
			return v
		}
		return config.ProviderDefaultBaseURL(config.ProviderGLM)
	case "deepseek":
		if v := os.Getenv("DEEPSEEK_BASE_URL"); v != "" {
			return v
		}
		if v := dbSettings.DeepSeekBaseURL; v != "" {
			return v
		}
		return config.ProviderDefaultBaseURL(config.ProviderDeepSeek)
	default:
		if v := os.Getenv("ANTHROPIC_BASE_URL"); v != "" {
			return v
		}
		if v := os.Getenv("ANTHROPIC_API_URL"); v != "" {
			return v
		}
		return dbSettings.AnthropicBaseURL
	}
}

// claudeMCPStartupSpecs returns the MCP specs to connect at agent start: a
// non-empty selection re-materializes ~/.woca/mcp.json from ~/.claude.json;
// an empty selection keeps the previously materialized file (if any), so
// agent start is always driven by the local copy under ~/.woca.
func claudeMCPStartupSpecs(root string, selected []string) ([]string, error) {
	if len(selected) > 0 {
		return syncMCPConfig(root, selected)
	}
	return claudeenv.LoadMCPConfig(root)
}

// syncMCPConfig filters ~/.claude.json's global servers down to the selection
// and always rewrites ~/.woca/mcp.json — unchecking everything clears it.
func syncMCPConfig(root string, selected []string) ([]string, error) {
	all, err := claudeenv.Servers()
	if err != nil {
		return nil, err
	}
	keep := make([]claudeenv.MCPServer, 0, len(selected))
	for _, s := range all {
		if slices.Contains(selected, s.Name) {
			keep = append(keep, s)
		}
	}
	if err := claudeenv.WriteMCPConfig(root, keep); err != nil {
		return nil, err
	}
	return claudeenv.LoadMCPConfig(root)
}

// ApplyClaudeEnv persists a claude-skills / claude-mcp checkbox selection,
// syncs the ~/.woca skill symlinks and mcp.json, and live-applies the skill
// set. MCP servers (re)connect at the next agent start.
func (ap *App) ApplyClaudeEnv(skills, mcp []string) error {
	if ap.Settings == nil {
		return fmt.Errorf("settings store unavailable")
	}
	cfg := ap.Settings.Load()
	if err := settings.Apply(&cfg, settings.KeyClaudeSkills, settings.FormatNameList(skills)); err != nil {
		return err
	}
	if err := settings.Apply(&cfg, settings.KeyClaudeMCP, settings.FormatNameList(mcp)); err != nil {
		return err
	}
	if err := ap.Settings.Save(cfg); err != nil {
		return err
	}
	root := wocaRoot()
	if _, err := claudeenv.SyncSkills(root, skills); err != nil {
		return err
	}
	// Always rewrite mcp.json so unchecking everything disconnects the servers
	// at the next start.
	if _, err := syncMCPConfig(root, mcp); err != nil {
		return err
	}
	// Live skill reload: loadSkills folds the plugin layer in (plugin
	// skills merge at their level, commands append).
	list := loadSkills(ap.Workdir, ap.Settings.Load().BuiltinSkills, pluginListOrEmpty(ap.Settings), ap.Log)
	ap.Agent.SetSkills(list)
	return nil
}

// pluginListOrEmpty loads the enabled marketplace plugins (the
// disabled-plugins setting skips whole plugins), swallowing errors: a
// broken plugin tree must not break a live skill reload. BuildAgent
// surfaces load errors via plugins.LoadWithSkipped directly.
func pluginListOrEmpty(st settings.Source) []plugins.Plugin {
	var disabled []string
	if st != nil {
		disabled = st.Load().DisabledPlugins
	}
	list, _, _ := plugins.LoadWithSkipped(plugins.DefaultRoot(), disabled)
	return list
}

// McpAuthRunner builds the OAuth runner shared by the McpAuth tool and
// `woca mcp auth`: tokens persist encrypted in the secrets table.
func McpAuthRunner(st settings.Source) func(ctx context.Context, server string) error {
	return func(ctx context.Context, server string) error {
		if st == nil {
			return fmt.Errorf("settings store unavailable; run `woca mcp auth %s <endpoint>` with the database enabled", server)
		}
		for _, spec := range os.Args {
			_, command, ok := strings.Cut(spec, "=")
			if !ok {
				continue
			}
			if name, _, found := strings.Cut(spec, "="); found && name != server {
				continue
			}
			if !strings.HasPrefix(command, "http://") && !strings.HasPrefix(command, "https://") {
				continue
			}
			flow := mcp.OAuthFlow{
				ServerName: server,
				Endpoint:   command,
				Client:     &http.Client{Timeout: 15 * time.Second},
				OpenBrowser: func(u string) error {
					OpenBrowser(u)
					return nil
				},
				SaveToken: func(token string) error {
					return st.SetSecret(mcp.McpTokenSecretPrefix+server+"_token", token)
				},
			}
			return mcp.RunOAuth(ctx, flow)
		}
		return fmt.Errorf("MCP server %q is not configured with an https endpoint (start woca with --mcp %s=https://…)", server, server)
	}
}
