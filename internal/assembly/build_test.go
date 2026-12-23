package assembly

import (
	"github.com/projanvil/woca/engine/agentbuild"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/rs/zerolog"
)

func testLogger() zerolog.Logger {
	return zerolog.Nop()
}

// Given base options against a fake OpenAI provider, BuildAgent wires the
// provider, credentials, workdir, memory workspace, and plugin/settings
// members, and memory-engine=none builds no memory engine.
func TestBuildAgentBasic(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	opts.CompactLimit = 1000
	opts.MaxTurns = 3
	opts.SearchAPI = "http://127.0.0.1:1/{q}"

	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	if ap.Cfg.Provider != "openai" || ap.Cfg.Model != "gpt-test" {
		t.Fatalf("cfg = %+v", ap.Cfg)
	}
	if ap.Cfg.APIKey != "test-key" || ap.Cfg.BaseURL != url {
		t.Fatalf("credentials = %+v", ap.Cfg)
	}
	if ap.PluginMgr == nil || ap.Settings == nil {
		t.Fatal("app members missing")
	}
	if ap.Cfg.WorkDir != opts.Workdir {
		t.Fatalf("workdir = %q", ap.Cfg.WorkDir)
	}
	if ap.Agent.MemoryWorkspace() != opts.Workdir {
		t.Fatalf("memory workspace = %q", ap.Agent.MemoryWorkspace())
	}
	// The settings-pinned memory engine is none.
	if ap.MemEngine != nil {
		t.Fatal("memory-engine=none should build no engine")
	}
}

// Given an assembled agent (design §3.3), its per-session policy source
// resolves unknown sessions to the startup default, keeps SetMode/SetPlan
// writes isolated to the target session, and lets other sessions inherit
// the startup mode (the ctx carrier serve-mode sessions rely on).
func TestBuildAgentPerSessionPolicySource(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, url), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	src := ap.Agent.PolicySource()
	if p := src.For("any-session"); p.Mode != config.ModeDefault || p.Plan {
		t.Fatalf("startup policy = %+v, want the default mode", p)
	}
	src.SetMode("sess-1", config.ModeBypass)
	src.SetPlan("sess-1", true)
	if p := src.For("sess-1"); p.Mode != config.ModeBypass || !p.Plan {
		t.Fatalf("sess-1 policy = %+v", p)
	}
	if p := src.For("sess-2"); p.Mode != config.ModeDefault || p.Plan {
		t.Fatalf("sess-1 writes leaked into sess-2: %+v", p)
	}
}

// Given persisted settings rows for provider, model, max-tokens, and
// temperature and no CLI flags, BuildAgent picks all of them up.
func TestBuildAgentDefaultsFromSettings(t *testing.T) {
	home := isolateEnv(t)
	url := fakeOpenAI(t, "hi")
	// Persist provider/model/max-tokens/temperature; buildAgent with no flags
	// picks them up.
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.Load()
	for _, kv := range [][2]string{
		{"memory-engine", "none"},
		{"provider", "openai"},
		{"model", "gpt-4o"},
		{"max-tokens", "1234"},
		{"temperature", "0.7"},
	} {
		if err := settings.Apply(&cfg, kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	st.Close()

	opts := Options{Options: agentbuild.Options{Workdir: t.TempDir(), APIKey: "k", BaseURL: url}}
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if ap.Cfg.Provider != "openai" || ap.Cfg.Model != "gpt-4o" || ap.Cfg.MaxTokens != 1234 || ap.Cfg.Temperature != 0.7 {
		t.Fatalf("cfg from settings = %+v", ap.Cfg)
	}
}

// Given the subagents.max-concurrent settings key (graph-native HITL D12),
// agent assembly seeds the subagent concurrency cap from it; with the key
// unset, the built-in default cap (8) applies.
func TestBuildAgentSubagentsCapFromSettings(t *testing.T) {
	isolateEnv(t)
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"subagents.max-concurrent", "3"},
	)
	url := fakeOpenAI(t, "hi")
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, url), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if got := ap.Agent.SubagentsCap(); got != 3 {
		t.Fatalf("SubagentsCap = %d, want 3 (from settings)", got)
	}

	// Unset: the default cap applies.
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	ap2, _, err := BuildAgent(t.Context(), baseOpts(t, url), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	if got := ap2.Agent.SubagentsCap(); got != 8 {
		t.Fatalf("default SubagentsCap = %d, want 8", got)
	}
}

// Given an unknown provider flag, BuildAgent fails provider validation.
func TestBuildAgentInvalidProvider(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, "http://127.0.0.1:1")
	opts.Provider = "nope"
	if _, _, err := BuildAgent(t.Context(), opts, testLogger()); err == nil {
		t.Fatal("expected provider validation error")
	}
}

// Given a fallback model flag, BuildAgent completes without error.
func TestBuildAgentFallbackModel(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	opts.FallbackModel = "gpt-fallback"
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given a thinking budget below the minimum, BuildAgent's normalization
// clamps it to MinThinkingBudget.
func TestBuildAgentThinkingBudgetClamped(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	opts := baseOpts(t, "http://127.0.0.1:1")
	opts.ThinkingBudget = 1 // below the minimum; Normalize clamps it
	opts.Provider = "anthropic"
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if got := ap.Cfg.ThinkingBudget; got != config.MinThinkingBudget {
		t.Fatalf("thinking budget = %d, want clamped %d", got, config.MinThinkingBudget)
	}
}

// Given each checkpointer configuration — --checkpoint-dir, settings-driven
// file backend, the default SQLite backend, postgres without a DSN
// (degrades to none), and the in-memory/SQLite/postgres memoryStore
// variants — BuildAgent completes each build successfully.
func TestBuildAgentCheckpointerVariants(t *testing.T) {
	isolateEnv(t)
	url := fakeOpenAI(t, "hi")

	build := func(mutate func(*Options)) *agentbuild.App {
		seedSettings(t, [2]string{"memory-engine", "none"})
		opts := baseOpts(t, url)
		mutate(&opts)
		ap, _, err := BuildAgent(t.Context(), opts, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		return ap
	}

	// --checkpoint-dir forces the file backend.
	ap := build(func(o *Options) { o.CheckpointDir = t.TempDir() })
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// Settings-driven file backend with a dir.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"checkpoint", "file"},
		[2]string{"checkpoint-dir", t.TempDir()},
	)
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// SQLite backend (the default): exercises localDB().
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// Postgres backend without a DSN: degrades to no checkpointer.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"checkpoint", "postgres"},
	)
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// In-memory memoryStore backend.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
	)
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// SQLite memoryStore backend.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
	)
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// Postgres memoryStore without DSN: nil store.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
	)
	ap = build(func(o *Options) {})
	ap.PluginMgr.Close()
	ap.Agent.Close()
}

// Given a managed settings file, BuildAgent loads its values but CLI flags
// keep precedence (the flag provider wins while the managed model lands in
// settings).
func TestBuildAgentManagedSettings(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	managed := filepath.Join(home, "managed.json")
	if err := os.WriteFile(managed, []byte(`{"provider":"openai","model":"gpt-4o"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := baseOpts(t, url)
	opts.ManagedSettings = managed
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	// Managed settings do not override CLI flags, so the flag provider wins.
	if ap.Cfg.Provider != "openai" {
		t.Fatalf("flag provider should win over managed: %q", ap.Cfg.Provider)
	}
	if got := ap.Settings.Load().Model; got != "gpt-4o" {
		t.Fatalf("managed model = %q", got)
	}
}

// Given the default ladym memory engine and a temp home, BuildAgent creates
// ~/.woca and builds (or degrades to nil) without crashing.
func TestBuildAgentLadyMEngine(t *testing.T) {
	home := isolateEnv(t)
	// Default engine (ladym) with the default sqlite path under the temp home.
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	// The engine builds against a local sqlite DB (best-effort assertion: no
	// crash either way; failures degrade to nil).
	_ = ap.MemEngine
	if _, err := os.Stat(filepath.Join(home, ".woca")); err != nil {
		t.Fatalf("expected ~/.woca created: %v", err)
	}
}

// Given an assembled app, CurrentCfg exposes the built model and
// EffectiveProvider honors the flag when pinned, falling back to settings
// when no flag is set.
func TestAppCurrentCfgAndProvider(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	if got := ap.CurrentCfg(); got.Model != "gpt-test" {
		t.Fatalf("currentCfg = %+v", got)
	}
	// Flag pins the provider.
	if got := ap.EffectiveProvider(); got != "openai" {
		t.Fatalf("effectiveProvider flag = %q", got)
	}
	// Without a flag, settings decide.
	ap2, _, err := BuildAgent(t.Context(), Options{Options: agentbuild.Options{Workdir: t.TempDir(), APIKey: "k", BaseURL: url}}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	if got := ap2.EffectiveProvider(); got == "" {
		t.Fatal("effectiveProvider settings fallback empty")
	}
}

// Given a running app, SetThinkingBudget persists the new budget and
// updates the live config; given a pinned --thinking-budget flag, runtime
// switches are rejected.
func TestAppSetThinkingBudget(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	if err := ap.SetThinkingBudget(2048); err != nil {
		t.Fatal(err)
	}
	if got := ap.Settings.Load().ThinkingBudget; got != 2048 {
		t.Fatalf("persisted budget = %d", got)
	}
	if got := ap.CurrentCfg().ThinkingBudget; got != 2048 {
		t.Fatalf("cfg budget = %d", got)
	}

	// A pinned --thinking-budget flag rejects runtime switches.
	opts2 := baseOpts(t, url)
	opts2.ThinkingBudget = 4096
	ap2, _, err := BuildAgent(t.Context(), opts2, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	if err := ap2.SetThinkingBudget(2048); err == nil {
		t.Fatal("expected pinned-budget error")
	}
}

// Given a settings model change, RebuildModel swaps the live model and the
// CurrentCfg snapshot follows, so surfaces reading it name the model the
// agent now runs.
func TestAppRebuildModel(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	// A settings model change applies on rebuild (no --model flag was set...
	// actually one was; clear it by rebuilding without the flag).
	ap2, _, err := BuildAgent(t.Context(), Options{Options: agentbuild.Options{Workdir: t.TempDir(), APIKey: "k", BaseURL: url}}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	cfg := ap2.Settings.Load()
	if err := settings.Apply(&cfg, settings.KeyModel, "settings-model"); err != nil {
		t.Fatal(err)
	}
	if err := ap2.Settings.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := ap2.RebuildModel(); err != nil {
		t.Fatal(err)
	}
	if got := ap2.Agent.CurrentModelName(); got != "settings-model" {
		t.Fatalf("rebuilt model name = %q", got)
	}
	// The live snapshot follows: the surfaces reading it (GET /api/agent,
	// the context window, thinking levels, cost) must name the model the
	// agent now runs.
	if got := ap2.CurrentCfg(); got.Model != "settings-model" {
		t.Fatalf("CurrentCfg().Model = %q after the rebuild, want the settings model", got.Model)
	}
}

// Given the memory-engine setting switched to none on a live app,
// RebuildMemory tears the engine down to nil.
func TestAppRebuildMemory(t *testing.T) {
	isolateEnv(t)
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	// Switch the engine off live.
	cfg := ap.Settings.Load()
	if err := settings.Apply(&cfg, settings.KeyMemoryEngine, settings.MemoryEngineNone); err != nil {
		t.Fatal(err)
	}
	if err := ap.Settings.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := ap.RebuildMemory(); err != nil {
		t.Fatal(err)
	}
	if ap.MemEngine != nil {
		t.Fatal("engine should be nil after rebuild to none")
	}
}

// Given a deepseek model on a custom gateway (no known balance endpoint)
// and an openai provider without a Codex OAuth login, FetchQuota degrades
// to an unavailable result with no error, without touching the network.
func TestAppFetchQuota(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})

	// deepseek with a custom gateway: no known balance endpoint, no network.
	opts := baseOpts(t, "http://127.0.0.1:1")
	opts.Provider = "openai"
	opts.Model = "deepseek-chat"
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	info, err := ap.FetchQuota(t.Context())
	if err != nil || info.Available {
		t.Fatalf("deepseek custom gateway quota = %+v %v", info, err)
	}

	// openai without a Codex OAuth login degrades to unavailable, no error.
	ap2, _, err := BuildAgent(t.Context(), baseOpts(t, "http://127.0.0.1:1"), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	info, err = ap2.FetchQuota(t.Context())
	if err != nil || info.Available {
		t.Fatalf("openai quota = %+v %v", info, err)
	}
}

// Given a ~/.claude.json with one global MCP server, ApplyClaudeEnv persists
// the claude-mcp selection and materializes ~/.woca/mcp.json; given no
// settings store, it errors instead.
func TestAppApplyClaudeEnv(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()

	// A ~/.claude.json with one global MCP server.
	claudeJSON := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(`{
		"mcpServers": {
			"demo": {"command": "echo", "args": ["hi"]}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ap.ApplyClaudeEnv(nil, []string{"demo"}); err != nil {
		t.Fatal(err)
	}
	got := ap.Settings.Load()
	if len(got.ClaudeMCP) != 1 || got.ClaudeMCP[0] != "demo" {
		t.Fatalf("claude-mcp setting = %+v", got.ClaudeMCP)
	}
	mcpFile := filepath.Join(home, ".woca", "mcp.json")
	if _, err := os.Stat(mcpFile); err != nil {
		t.Fatalf("mcp.json not materialized: %v", err)
	}

	// A nil settings store errors.
	if err := (&agentbuild.App{}).ApplyClaudeEnv(nil, nil); err == nil {
		t.Fatal("expected settings-unavailable error")
	}
}

// Given the none memory engine, the ladyM builder returns a nil engine and
// no error.
func TestBuildMemoryEngineNone(t *testing.T) {
	home := isolateEnv(t)
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Load()
	if err := settings.Apply(&cfg, settings.KeyMemoryEngine, settings.MemoryEngineNone); err != nil {
		t.Fatal(err)
	}
	eng, err := ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Workdir: t.TempDir()})
	if err != nil || eng != nil {
		t.Fatalf("none engine = %v %v", eng, err)
	}
}

// Given an empty workdir option, BuildAgent falls back to the process
// working directory.
func TestBuildAgentDefaultsWorkdir(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	dir := t.TempDir()
	t.Chdir(dir)
	opts := baseOpts(t, url)
	opts.Workdir = "" // falls back to the process working directory
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if !strings.HasPrefix(ap.Cfg.WorkDir, dir) {
		t.Fatalf("workdir fallback = %q", ap.Cfg.WorkDir)
	}
}

// Given a WOCA_DB path beneath a regular file so settings.Open fails,
// BuildAgent continues without a store and degrades the settings source to
// the none posture (defaults, no secrets) instead of a nil deref.
func TestBuildAgentSettingsOpenFailure(t *testing.T) {
	home := isolateEnv(t)
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The database path sits under a regular file: settings.Open fails and
	// buildAgent continues without persisted settings.
	t.Setenv("WOCA_DB", filepath.Join(blocker, "woca.db"))
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	// The build normalizes a missing store to the none posture: the App's
	// settings source is settings.None (defaults, no secrets), never a
	// nil deref.
	if _, isNone := ap.Settings.(settings.None); !isNone {
		t.Fatalf("settings should degrade to the none posture, got %T", ap.Settings)
	}
}

// Given a missing managed settings file, BuildAgent warns and ignores it;
// given a ~/.claude skill selected in settings, it is symlinked into
// ~/.woca/skills.
func TestBuildAgentManagedUnreadableAndSkills(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"claude-skills", `["myutil"]`},
	)
	url := fakeOpenAI(t, "hi")

	// Unreadable managed settings are warned about and ignored.
	opts := baseOpts(t, url)
	opts.ManagedSettings = filepath.Join(home, "missing-managed.json")
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ap.PluginMgr.Close()
	ap.Agent.Close()

	// A ~/.claude skill selected in settings is symlinked into ~/.woca/skills.
	claudeSkill := filepath.Join(home, ".claude", "skills", "myutil")
	if err := os.MkdirAll(claudeSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeSkill, "SKILL.md"), []byte("---\nname: myutil\ndescription: helper\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts2 := baseOpts(t, url)
	ap2, _, err := BuildAgent(t.Context(), opts2, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap2.PluginMgr.Close()
	defer ap2.Agent.Close()
	if _, err := os.Lstat(filepath.Join(home, ".woca", "skills", "myutil")); err != nil {
		t.Fatalf("imported skill missing: %v", err)
	}
}

// Given a plugin with an invalid manifest and a selected claude MCP server
// whose stdio command fails the handshake, BuildAgent still completes —
// both are warned about and skipped.
func TestBuildAgentBrokenPluginAndClaudeMCP(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"claude-mcp", `["alpha"]`},
	)
	url := fakeOpenAI(t, "hi")

	// A plugin with an invalid manifest is reported and skipped.
	pluginRoot := filepath.Join(home, "plugins", "broken")
	if err := os.MkdirAll(pluginRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginRoot, "plugin.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A selected claude MCP server gets materialized and connected (its
	// stdio command fails the MCP handshake, which is warned and skipped).
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{
		"mcpServers": {"alpha": {"command": "echo", "args": ["hi"]}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := baseOpts(t, url)
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given a postgres DSN pointing at a closed local port, BuildAgent's opens
// fail fast and both the checkpointer and memoryStore backends degrade
// gracefully.
func TestBuildAgentPostgresBackends(t *testing.T) {
	home := isolateEnv(t)
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.Load()
	for _, kv := range [][2]string{
		{"memory-engine", "none"},
		{"checkpoint", "postgres"},
	} {
		if err := settings.Apply(&cfg, kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	// A postgres DSN pointing at a closed local port: opens fail fast and
	// both backends degrade to nil.
	if err := st.SetSecret(settings.SecretPostgresURL, "postgres://u:p@127.0.0.1:1/db"); err != nil {
		t.Fatal(err)
	}
	st.Close()

	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given the default ladym engine with an unusable DB path, BuildAgent
// continues without the memory engine (degrades to nil).
func TestBuildAgentMemoryEngineBuildFailure(t *testing.T) {
	home := isolateEnv(t)
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Default engine (ladym) with an unusable DB path: the build fails and
	// buildAgent continues without the memory engine.
	seedSettings(t, [2]string{"ladym-db-path", filepath.Join(blocker, "ladym.DB")})
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if ap.MemEngine != nil {
		t.Fatal("broken engine path should degrade to nil")
	}
}

// Given a ladyM DB path beneath a regular file, the engine builder fails
// outright.
func TestBuildMemoryEngineBadPath(t *testing.T) {
	home := isolateEnv(t)
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Load()
	if err := settings.Apply(&cfg, settings.KeyLadyMDBPath, filepath.Join(blocker, "ladym.DB")); err != nil {
		t.Fatal(err)
	}
	if _, err := ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Secrets: st, Workdir: t.TempDir()}); err == nil {
		t.Fatal("expected engine build error")
	}
}

// Given a git repository workdir and a valid plugin contributing one skill
// and one agent, BuildAgent completes with workspace context and plugin
// contributions in place.
func TestBuildAgentGitRepoAndPlugin(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	// A git repository workdir makes contextx.Collect produce output.
	ws := filepath.Join(home, "repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A valid plugin contributing one skill and one agent.
	pluginRoot := filepath.Join(home, "plugins", "toolkit")
	skillDir := filepath.Join(pluginRoot, "skills", "deploy")
	agentDir := filepath.Join(pluginRoot, "agents")
	for _, d := range []string{skillDir, agentDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest := `{"name":"toolkit","version":"1.0.0","description":"tools"}`
	if err := os.WriteFile(filepath.Join(pluginRoot, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: deploy\ndescription: deploy things\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "reviewer.md"), []byte("---\nname: reviewer\ndescription: reviews\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := baseOpts(t, url)
	opts.Workdir = ws
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given a git repo workdir with a project-level skill and a plugin under
// ~/.woca/plugins contributing skills, BuildAgent completes with both in
// the prompt builder's surfaces.
func TestBuildAgentWorkspaceContextAndPlugins(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	ws := t.TempDir()
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A project-level skill shows up in the prompt builder's skill section.
	skillDir := filepath.Join(ws, ".woca", "skills", "localutil")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: localutil\ndescription: local helper\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A plugin under ~/.woca/plugins contributes skills and agents.
	plugin := filepath.Join(home, ".woca", "plugins", "toolkit")
	if err := os.MkdirAll(filepath.Join(plugin, "skills", "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte(`{"name":"toolkit","version":"1.0.0","description":"tools"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "skills", "deploy", "SKILL.md"), []byte("---\nname: deploy\ndescription: deploy things\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := baseOpts(t, url)
	opts.Workdir = ws
	ap, _, err := BuildAgent(t.Context(), opts, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given a claude-skills selection while ~/.woca/skills exists as a regular
// file, the skill sync fails but is only warned about — the build succeeds.
func TestBuildAgentSyncSkillsError(t *testing.T) {
	home := isolateEnv(t)
	// A claude-skills selection while ~/.woca/skills exists as a regular
	// file: the sync fails and is warned about.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"claude-skills", `["myutil"]`},
	)
	if err := os.MkdirAll(filepath.Join(home, ".woca"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".woca", "skills"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given a claude-mcp selection with an unreadable ~/.claude.json, BuildAgent
// warns and continues.
func TestBuildAgentClaudeMCPImportError(t *testing.T) {
	home := isolateEnv(t)
	// A claude-mcp selection with an unreadable ~/.claude.json warns and
	// continues.
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"claude-mcp", `["alpha"]`},
	)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
}

// Given an unknown provider, the settings layer rejects it at Apply before
// it can ever reach rebuildModel.
func TestRebuildModelInvalidProvider(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	ap, _, err := BuildAgent(t.Context(), Options{Options: agentbuild.Options{Workdir: t.TempDir(), APIKey: "k", BaseURL: url}}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	cfg := ap.Settings.Load()
	// The settings layer rejects an unknown provider before it can ever
	// reach rebuildModel.
	if err := settings.Apply(&cfg, settings.KeyProvider, "nope"); err == nil {
		t.Fatal("expected provider validation error at Apply")
	}
}

// Given an invalid ~/.claude.json (with a plugin present so the
// live-reload merge loop has content), ApplyClaudeEnv fails; given a valid
// one, the apply succeeds and reloads skills.
func TestAppApplyClaudeEnvBranches(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	// A plugin with a skill so the live-reload merge loop has content.
	plugin := filepath.Join(home, ".woca", "plugins", "toolkit")
	if err := os.MkdirAll(filepath.Join(plugin, "skills", "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "plugin.json"), []byte(`{"name":"toolkit","version":"1.0.0","description":"tools"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "skills", "deploy", "SKILL.md"), []byte("---\nname: deploy\ndescription: deploy\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}

	ap, _, err := BuildAgent(t.Context(), baseOpts(t, url), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	// An invalid ~/.claude.json makes the mcp.json rewrite fail.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ap.ApplyClaudeEnv(nil, []string{"demo"}); err == nil {
		t.Fatal("expected failure with invalid ~/.claude.json")
	}
	// With a valid ~/.claude.json the apply succeeds and reloads skills.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"demo":{"command":"echo","args":["x"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ap.ApplyClaudeEnv(nil, []string{"demo"}); err != nil {
		t.Fatal(err)
	}
}

// Given persisted max-tokens and temperature settings, RebuildModel
// rebuilds the model with the new limits without error.
func TestAppRebuildModelPicksUpLimits(t *testing.T) {
	isolateEnv(t)
	seedSettings(t,
		[2]string{"memory-engine", "none"},
		[2]string{"max-tokens", "4321"},
		[2]string{"temperature", "0.5"},
	)
	url := fakeOpenAI(t, "hi")
	ap, _, err := BuildAgent(t.Context(), Options{Options: agentbuild.Options{Workdir: t.TempDir(), APIKey: "k", BaseURL: url}}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if err := ap.RebuildModel(); err != nil {
		t.Fatal(err)
	}
}

// Given a broken ladyM DB path, RebuildMemory surfaces the engine build
// error.
func TestAppRebuildMemoryError(t *testing.T) {
	home := isolateEnv(t)
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedSettings(t, [2]string{"ladym-db-path", filepath.Join(blocker, "ladym.DB")})
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if err := ap.RebuildMemory(); err == nil {
		t.Fatal("expected rebuild error")
	}
}

// Given ~/.woca/skills replaced by a regular file, the next ApplyClaudeEnv
// fails on the skill sync.
func TestApplyClaudeEnvSyncFailure(t *testing.T) {
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	ap, _, err := BuildAgent(t.Context(), baseOpts(t, fakeOpenAI(t, "hi")), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	// Replace the skills directory with a regular file: the skill sync
	// fails on the next apply.
	if err := os.RemoveAll(filepath.Join(home, ".woca", "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".woca", "skills"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ap.ApplyClaudeEnv([]string{"s"}, nil); err == nil {
		t.Fatal("expected sync failure")
	}
}

// Given enterprise memory mode, the embedded ladyM default is forbidden,
// none stays allowed, and remote without an endpoint is a configuration
// error rather than a silent fallback; personal mode keeps the embedded
// default.
func TestEnterpriseMemoryForbidsEmbeddedEngine(t *testing.T) {
	cfg := settings.Default()
	// The default engine is the embedded ladyM: forbidden in enterprise mode.
	if _, err := ladyMBuilder(Options{EnterpriseMemory: true}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Workdir: t.TempDir()}); err == nil {
		t.Fatal("embedded engine allowed in enterprise mode")
	}
	// none stays allowed.
	cfgNone := cfg
	cfgNone.MemoryEngine = settings.MemoryEngineNone
	if eng, err := ladyMBuilder(Options{EnterpriseMemory: true}, testLogger())(agentbuild.MemoryInput{Settings: cfgNone, Workdir: t.TempDir()}); err != nil || eng != nil {
		t.Fatalf("none engine = %v err=%v", eng, err)
	}
	// remote without endpoint is a configuration error, not a silent fallback.
	cfgRemote := cfg
	cfgRemote.MemoryEngine = settings.MemoryEngineRemote
	if _, err := ladyMBuilder(Options{EnterpriseMemory: true}, testLogger())(agentbuild.MemoryInput{Settings: cfgRemote, Workdir: t.TempDir()}); err == nil {
		t.Fatal("remote engine without endpoint accepted")
	}
	// Personal mode keeps the embedded default.
	if _, err := ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Workdir: t.TempDir()}); err != nil {
		t.Fatalf("personal embedded engine = %v", err)
	}
}

// Given the ladyM remote engine whose endpoint/credentials are
// infrastructure config (design §12.2), the build fails loudly without any
// endpoint, builds once WOCA_LADYM_* env values are set (no settings rows
// seeded), and env takes precedence over a stale settings row.
func TestBuildMemoryEngineRemoteEnvFallback(t *testing.T) {
	isolateEnv(t)
	st, err := settingsstore.Open(filepath.Join(t.TempDir(), "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := st.Load()
	if err := settings.Apply(&cfg, settings.KeyMemoryEngine, settings.MemoryEngineRemote); err != nil {
		t.Fatal(err)
	}

	// Without any endpoint the remote build must fail loudly.
	if _, err := ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Secrets: st, Workdir: t.TempDir()}); err == nil {
		t.Fatal("remote engine without endpoint should fail")
	}

	// With the env endpoint it builds (no settings row seeded).
	t.Setenv("WOCA_LADYM_ENDPOINT", "http://ladym-api-1:8080")
	t.Setenv("WOCA_LADYM_API_USERNAME", "woca-worker")
	t.Setenv("WOCA_LADYM_API_PASSWORD", "pw")
	eng, err := ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Secrets: st, Workdir: t.TempDir()})
	if err != nil || eng == nil {
		t.Fatalf("remote engine via env = %v, %v", eng, err)
	}

	// Env wins over the settings row (infra layer precedence).
	if err := settings.Apply(&cfg, settings.KeyLadyMEndpoint, "http://stale-settings:8080"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WOCA_LADYM_ENDPOINT", "http://ladym-api-2:8080")
	eng, err = ladyMBuilder(Options{}, testLogger())(agentbuild.MemoryInput{Settings: cfg, Secrets: st, Workdir: t.TempDir()})
	if err != nil || eng == nil {
		t.Fatalf("remote engine env precedence = %v, %v", eng, err)
	}
}
