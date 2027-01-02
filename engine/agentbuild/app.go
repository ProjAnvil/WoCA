// agentbuild/app.go is the assembled App: effective-config access,
// thinking-budget persistence, and live model and memory rebuilds.

package agentbuild

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/pluginrt"
	"github.com/projanvil/woca/engine/quota"
	"github.com/projanvil/woca/engine/settings"
)

// App bundles the assembled runtime: the agent, its effective config, the
// startup flags (for re-resolution), the persistent settings store, the
// memoryStore, and the factual-memory engine (ladyM; nil when disabled or
// unavailable). memMu guards the MemEngine swap in RebuildMemory; the
// agent's own engine pointer carries its own lock.
type App struct {
	Agent     *agent.Agent
	Cfg       config.Config
	Opts      Options
	Settings  settings.Source
	PluginMgr *pluginrt.Manager
	// Workdir is the resolved (absolute) working directory the agent runs
	// in; skill reloads after a claude-env selection change re-read from it.
	Workdir string
	// Log is the process logger, used by post-build reloads
	// (ApplyClaudeEnv) for merge-conflict lines.
	Log zerolog.Logger
	// Teardown holds build-time resource releases (e.g. destroying the
	// sandbox session a sandboxed executor provisioned). Entry points run
	// them at shutdown, after the agent and plugin manager close.
	Teardown []func()

	// skillExcludes holds the capability-gated builtin skills withheld at
	// assembly (the interactive-apps authoring skill when apps-enabled is
	// off). Post-build reloads (ApplyClaudeEnv) re-read the skill layers
	// and must withhold the same names from the same startup snapshot — a
	// live re-read would drift from the toolset the process assembled.
	skillExcludes []string

	memMu     sync.Mutex
	MemEngine memory.Engine
	// Rebuild holds dependent-assembly rebuild hooks (model/memory
	// hot-swaps after a settings change). The assembly layer appends one
	// per auxiliary agent it built (the workflow plane's dedicated
	// assembly); the settings-driven rebuild callback runs them after the
	// serving agent's own rebuild, so a provider or model change reaches
	// every assembly, not just the serving one.
	Rebuild []func() error
	// Exec is the process-side executor the composition root assembled
	// (local, or the sandbox backend when one is configured): the plane
	// app-level tools route commands through, the same backend the
	// built-in toolset uses.
	Exec executor.Executor
	// cfgMu guards the Cfg copy against runtime mutations (thinking-level
	// switches) racing snapshot readers (CfgLive, RebuildModel).
	cfgMu sync.RWMutex
}

// CurrentCfg returns a copy of the effective configuration under the lock.
func (ap *App) CurrentCfg() config.Config {
	ap.cfgMu.RLock()
	defer ap.cfgMu.RUnlock()
	return ap.Cfg
}

// effectiveProvider resolves the provider the same way RebuildModel does:
// startup flag first, then the settings database.
func (ap *App) EffectiveProvider() string {
	if ap.Opts.Provider != "" {
		return ap.Opts.Provider
	}
	return ap.Settings.Load().Provider
}

// SetThinkingBudget persists the extended-thinking budget to the settings
// database, updates the effective config, and rebuilds the chat model so the
// change applies from the next model call. A --thinking-budget flag pins the
// value; runtime switches are rejected in that case.
func (ap *App) SetThinkingBudget(budget int) error {
	if ap.Opts.ThinkingBudget != 0 {
		return fmt.Errorf("thinking budget is pinned by the --thinking-budget flag (restart without it to switch at runtime)")
	}
	cfg := ap.Settings.Load()
	if err := settings.Apply(&cfg, settings.KeyThinkingBudget, strconv.Itoa(budget)); err != nil {
		return err
	}
	if err := ap.Settings.Save(cfg); err != nil {
		return err
	}
	ap.cfgMu.Lock()
	ap.Cfg.ThinkingBudget = budget
	ap.cfgMu.Unlock()
	return ap.RebuildModel()
}

// RebuildModel reconstructs the chat model from the current effective
// configuration (startup flags + live settings from the database) and swaps
// it into the agent. Used by the settings UIs after provider, model, base
// URL, or API key changes. The model id is re-resolved from settings (a
// startup --model flag still wins), so the settings UI's model switch takes
// effect live — and, through the name-keyed prompt cache, refreshes the
// model named in the system prompt.
//
// The configuration the model was built from becomes the live snapshot
// (CurrentCfg): its readers — GET /api/agent, the context indicator's
// window, the thinking levels a model supports, the cost of its usage —
// must name the model the agent runs, not the one it started with.
func (ap *App) RebuildModel() error {
	dbSettings := ap.Settings.Load()
	provider := ap.EffectiveProvider()
	cfg := ap.CurrentCfg()
	cfg.Provider = config.Provider(provider)
	cfg.APIKey = ResolveKey(ap.Opts.APIKey, provider, ap.Settings)
	cfg.BaseURL = ResolveBaseURL(ap.Opts.BaseURL, provider, dbSettings)
	if v := dbSettings.Model; v != "" && ap.Opts.Model == "" {
		cfg.Model = v
	}
	if v := dbSettings.MaxTokens; v != 0 && ap.Opts.MaxTokens == 0 {
		cfg.MaxTokens = v
	}
	if v := dbSettings.Temperature; v != 0 && ap.Opts.Temperature == 0 {
		cfg.Temperature = v
	}
	m, err := config.BuildModel(cfg)
	if err != nil {
		return err
	}
	if err := ap.Agent.SetModel(m); err != nil {
		return err
	}
	ap.cfgMu.Lock()
	ap.Cfg = cfg
	ap.cfgMu.Unlock()
	return nil
}

// memoryCloseGrace is how long a superseded memory engine stays open after a
// rebuild so in-flight prefetch/tool calls on it degrade to a logged error
// instead of racing a Close.
const memoryCloseGrace = 60 * time.Second

// RebuildMemory reconstructs the memory engine from live settings and swaps
// it into the agent. The old engine closes after a grace period so in-flight
// prefetch/tool calls on it degrade to a logged error instead of racing a
// Close.
func (ap *App) RebuildMemory() error {
	dbSettings := ap.Settings.Load()
	if ap.Opts.MemoryBuilder == nil {
		return nil
	}
	eng, err := ap.Opts.MemoryBuilder(MemoryInput{
		Settings:  dbSettings,
		ChatModel: ap.Agent.CurrentModel(),
		Secrets:   ap.Settings,
		Workdir:   ap.Cfg.WorkDir,
	})
	if err != nil {
		return err
	}
	ap.memMu.Lock()
	old := ap.MemEngine
	ap.MemEngine = eng
	ap.memMu.Unlock()
	ap.Agent.SetMemoryEngine(eng)
	if old != nil {
		go func() {
			time.Sleep(memoryCloseGrace)
			_ = old.Close()
		}()
	}
	return nil
}

// FetchQuota queries the provider's account usage (the provider-template
// dispatch: GLM Coding Plan monitor, DeepSeek balance, official OAuth
// subscriptions) with the credentials the chat model uses.
func (ap *App) FetchQuota(ctx context.Context) (quota.Info, error) {
	dbSettings := ap.Settings.Load()
	provider := ap.EffectiveProvider()
	return quota.Fetch(ctx, provider,
		ResolveBaseURL(ap.Opts.BaseURL, provider, dbSettings),
		ResolveKey(ap.Opts.APIKey, provider, ap.Settings),
		nil)
}
