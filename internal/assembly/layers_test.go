package assembly

import (
	"bytes"
	"github.com/projanvil/woca/engine/agentbuild"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/merge"
	"github.com/projanvil/woca/engine/plugins"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/skills"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// writeFileT creates path's parent dirs and writes content.
func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Given the same skill name planted in user, deep-workdir .woca/.claude,
// and root layers, LoadSkills resolves the conflict to the workdir
// .woca/skills winner (D2 breaking flip), keeps the user-only skill, and
// logs the resolved conflict naming the winning source.
func TestLoadSkillsLayered(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	writeFileT(t, filepath.Join(root, ".git", ".keep"), "")
	writeFileT(t, filepath.Join(home, ".woca", "skills", "dup", "SKILL.md"), "USER SKILL")
	writeFileT(t, filepath.Join(root, ".claude", "skills", "dup", "SKILL.md"), "ROOT CLAUDE")
	writeFileT(t, filepath.Join(deep, ".woca", "skills", "dup", "SKILL.md"), "DEEP WOCA")
	writeFileT(t, filepath.Join(deep, ".claude", "skills", "dup", "SKILL.md"), "DEEP CLAUDE")
	writeFileT(t, filepath.Join(home, ".woca", "skills", "only-user", "SKILL.md"), "USER ONLY")
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	var buf bytes.Buffer
	list := agentbuild.LoadSkills(deep, nil, nil, zerolog.New(&buf))

	byName := map[string]skills.Skill{}
	for _, s := range list {
		byName[s.Name] = s
	}
	if got := byName["dup"]; len(got.Body) == 0 || got.Body != "DEEP WOCA" {
		t.Fatalf("dup winner must be workDir .woca/skills (D2 breaking flip), got %q", got.Body)
	}
	if got := byName["only-user"]; got.Body != "USER ONLY" {
		t.Fatalf("user-only skill missing: %+v", list)
	}
	logs := buf.String()
	if !strings.Contains(logs, "config merge conflict resolved") {
		t.Fatalf("conflicts not logged: %q", logs)
	}
	if !strings.Contains(logs, filepath.Join(deep, ".woca", "skills", "dup", "SKILL.md")) {
		t.Fatalf("winner source not in logs: %q", logs)
	}
}

// Given the same skill in both .woca and .claude under one directory (no
// .git), the same-dir .woca copy wins the merge.
func TestLoadSkillsSameDirWocaBeatsClaude(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir() // no .git: only this directory is considered
	writeFileT(t, filepath.Join(dir, ".woca", "skills", "dup", "SKILL.md"), "WOCA")
	writeFileT(t, filepath.Join(dir, ".claude", "skills", "dup", "SKILL.md"), "CLAUDE")
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	list := agentbuild.LoadSkills(dir, []string{"none"}, nil, zerolog.Nop())
	if len(list) != 1 || list[0].Body != "WOCA" {
		t.Fatalf("same-dir .woca must beat .claude, got %+v", list)
	}
}

// Given a far (repo-root) .woca skill and a near (subdirectory) .claude
// skill with the same name, the nearer .claude copy wins.
func TestLoadSkillsNearClaudeBeatsFarWoca(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	deep := filepath.Join(root, "a")
	writeFileT(t, filepath.Join(root, ".git", ".keep"), "")
	writeFileT(t, filepath.Join(root, ".woca", "skills", "dup", "SKILL.md"), "FAR WOCA")
	writeFileT(t, filepath.Join(deep, ".claude", "skills", "dup", "SKILL.md"), "NEAR CLAUDE")
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	list := agentbuild.LoadSkills(deep, []string{"none"}, nil, zerolog.Nop())
	if len(list) != 1 || list[0].Body != "NEAR CLAUDE" {
		t.Fatalf("near .claude must beat far .woca, got %+v", list)
	}
}

// Given the same agent name in the user and workspace layers, LoadAgents
// resolves the conflict to the workspace copy, keeps the user-only agent,
// and logs the resolved conflict.
func TestLoadAgentsLayered(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	deep := filepath.Join(root, "a")
	writeFileT(t, filepath.Join(root, ".git", ".keep"), "")
	writeFileT(t, filepath.Join(home, ".woca", "agents", "dup.md"), "---\nname: dup\ndescription: user\n---\nUSER AGENT")
	writeFileT(t, filepath.Join(deep, ".woca", "agents", "dup.md"), "---\nname: dup\ndescription: ws\n---\nWS AGENT")
	writeFileT(t, filepath.Join(home, ".woca", "agents", "only-user.md"), "---\nname: only-user\ndescription: u\n---\nONLY USER")
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	var buf bytes.Buffer
	list := agentbuild.LoadAgents(deep, zerolog.New(&buf))

	byName := map[string]string{}
	for _, d := range list {
		byName[d.Name] = d.Prompt
	}
	if byName["dup"] != "WS AGENT" {
		t.Fatalf("dup winner must be workspace, got %q", byName["dup"])
	}
	if byName["only-user"] != "ONLY USER" {
		t.Fatalf("user-only agent missing: %+v", list)
	}
	if !strings.Contains(buf.String(), "config merge conflict resolved") {
		t.Fatalf("conflicts not logged: %q", buf.String())
	}
}

// Given MCP specs from flag, workspace, and user layers (with duplicates
// and one invalid entry), MergeMCPSpecs resolves conflicts by flag
// precedence, keeps layer-unique specs, warns on the invalid spec, and
// logs the resolved conflicts (HOME pinned so no host managed overlay
// leaks into the assertion).
func TestMergeMCPSpecs(t *testing.T) {
	// mergeMCPSpecs folds in the managed layer from the real woca home —
	// pin HOME so a host that once materialized a managed overlay (e.g.
	// mcp.json with a fetch server) cannot leak into the assertion.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WOCA_HOME", "")
	var buf bytes.Buffer
	got := agentbuild.MergeMCPSpecs(
		[]string{"dup=flag-cmd", "flagonly=flag-cmd", "dup2=flag-a", "dup2=flag-b", "bad-no-eq"},
		[]string{"dup=ws-cmd", "wsonly=ws-cmd"},
		[]string{"dup=user-cmd", "useronly=user-cmd"},
		nil,
		zerolog.New(&buf),
	)
	slices.Sort(got)
	want := []string{"dup2=flag-a", "dup=flag-cmd", "flagonly=flag-cmd", "useronly=user-cmd", "wsonly=ws-cmd"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	logs := buf.String()
	if !strings.Contains(logs, "config merge conflict resolved") {
		t.Fatalf("conflicts not logged: %q", logs)
	}
	if !strings.Contains(logs, "invalid mcp spec") {
		t.Fatalf("invalid spec not warned: %q", logs)
	}
}

// Given mode flags (skip/accept/readonly/plan), an explicit --mode string,
// or none of them, ResolveMode maps each combination to its permission mode.
func TestResolveMode(t *testing.T) {
	cases := []struct {
		name                   string
		mode                   string
		skip, accept, ro, plan bool
		want                   config.PermissionMode
	}{
		{"default", "", false, false, false, false, config.ModeDefault},
		{"bypass", "", true, false, false, false, config.ModeBypass},
		{"accept", "", false, true, false, false, config.ModeAcceptEdits},
		{"readonly", "", false, false, true, false, config.ModeReadOnly},
		{"plan", "", false, false, false, true, config.ModePlan},
		{"explicit", "bypassPermissions", false, false, false, false, config.ModeBypass},
	}
	for _, c := range cases {
		if got := agentbuild.ResolveMode(c.mode, c.skip, c.accept, c.ro, c.plan); got != c.want {
			t.Errorf("%s: resolveMode = %q, want %q", c.name, got, c.want)
		}
	}
}

// Given a workspace settings.json with permissions allow/deny lists,
// LoadPermissions returns rules that deny rm commands and allow git ones.
func TestLoadPermissions(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, ".woca", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"permissions":{"deny":["Bash(rm *)"],"allow":["Bash(git *)","Read"]}}`
	if err := os.WriteFile(settings, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rules := agentbuild.LoadPermissions(dir)
	if rules == nil {
		t.Fatal("rules should not be nil")
	}
	if action, ok := rules.Action("Bash", map[string]any{"command": "rm -rf /"}); !ok || action != "deny" {
		t.Fatalf("rm should be denied: %q %v", action, ok)
	}
	if action, ok := rules.Action("Bash", map[string]any{"command": "git status"}); !ok || action != "allow" {
		t.Fatalf("git should be allowed: %q %v", action, ok)
	}
}

// Given a workspace settings.json with a PreToolUse hook, LoadHooksConfig
// loads the matcher and command into the hooks config.
func TestLoadHooksConfig(t *testing.T) {
	dir := t.TempDir()
	settings := filepath.Join(dir, ".woca", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`
	if err := os.WriteFile(settings, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := agentbuild.LoadHooksConfig(dir, nil)
	if len(cfg.PreToolUse) != 1 || cfg.PreToolUse[0].Hooks[0].Command != "echo hi" {
		t.Fatalf("hooks = %+v", cfg)
	}
}

// Given one workspace skill directory with a SKILL.md, LoadSkills loads it.
func TestLoadSkills(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	skillDir := filepath.Join(dir, ".woca", "skills", "commit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: commit\ndescription: commit\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := agentbuild.LoadSkills(dir, []string{"none"}, nil, zerolog.Nop())
	if len(list) != 1 || list[0].Name != "commit" {
		t.Fatalf("skills = %+v", list)
	}
}

// Given a skill list, SkillManifest renders the "- name: description"
// bullet list.
func TestSkillManifest(t *testing.T) {
	got := agentbuild.SkillManifest([]skills.Skill{{Name: "commit", Description: "commit stuff"}})
	if got != "- commit: commit stuff\n" {
		t.Fatalf("skillManifest = %q", got)
	}
}

// Given an isolated HOME, WocaRoot resolves to $HOME/.woca.
func TestWocaRoot(t *testing.T) {
	home := isolateEnv(t)
	if got := agentbuild.WocaRoot(); got != filepath.Join(home, ".woca") {
		t.Fatalf("wocaRoot = %q", got)
	}
}

// Given a --managed-settings flag, an env var, or neither,
// ManagedSettingsPath resolves in that precedence order, defaulting to
// empty when no /etc file exists on the host.
func TestManagedSettingsPath(t *testing.T) {
	if got := agentbuild.ManagedSettingsPath("/flag.json"); got != "/flag.json" {
		t.Fatalf("flag = %q", got)
	}
	t.Setenv("WOCA_MANAGED_SETTINGS", "/env.json")
	if got := agentbuild.ManagedSettingsPath(""); got != "/env.json" {
		t.Fatalf("env = %q", got)
	}
	os.Unsetenv("WOCA_MANAGED_SETTINGS")
	if got := agentbuild.ManagedSettingsPath(""); got != "" {
		t.Fatalf("default (no /etc file on test hosts) = %q", got)
	}
}

// Given no credentials file, bad JSON, then a valid one, LoadOAuthAccessToken
// returns empty, empty, and the token respectively.
func TestLoadOAuthAccessToken(t *testing.T) {
	home := isolateEnv(t)
	if got := agentbuild.LoadOAuthAccessToken(); got != "" {
		t.Fatalf("missing file = %q", got)
	}
	dir := filepath.Join(home, ".woca")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.LoadOAuthAccessToken(); got != "" {
		t.Fatalf("bad json = %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`{"access_token":"tok-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.LoadOAuthAccessToken(); got != "tok-1" {
		t.Fatalf("token = %q", got)
	}
}

// Given flag, env var, settings-store secret, and OAuth token sources for
// API keys, ResolveKey resolves in that precedence order per provider
// (openai env then db; anthropic env, db, then the OAuth token file).
func TestResolveKey(t *testing.T) {
	home := isolateEnv(t)
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if got := agentbuild.ResolveKey("flag-key", "openai", st); got != "flag-key" {
		t.Fatalf("flag wins: %q", got)
	}

	t.Setenv("OPENAI_API_KEY", "env-openai")
	if got := agentbuild.ResolveKey("", "openai", st); got != "env-openai" {
		t.Fatalf("openai env: %q", got)
	}
	os.Unsetenv("OPENAI_API_KEY")
	if err := st.SetSecret(settings.SecretOpenAIAPIKey, "db-openai"); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.ResolveKey("", "openai", st); got != "db-openai" {
		t.Fatalf("openai db: %q", got)
	}

	// Default provider (anthropic): env, then db secret, then OAuth token.
	t.Setenv("ANTHROPIC_API_KEY", "env-anthropic")
	if got := agentbuild.ResolveKey("", "anthropic", st); got != "env-anthropic" {
		t.Fatalf("anthropic env: %q", got)
	}
	os.Unsetenv("ANTHROPIC_API_KEY")
	if err := st.SetSecret(settings.SecretAnthropicAPIKey, "db-anthropic"); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.ResolveKey("", "anthropic", st); got != "db-anthropic" {
		t.Fatalf("anthropic db: %q", got)
	}
	if err := st.SetSecret(settings.SecretAnthropicAPIKey, ""); err != nil {
		t.Fatal(err)
	}
	// Falls back to the OAuth token file.
	dir := filepath.Join(home, ".woca")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`{"access_token":"oauth-tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.ResolveKey("", "anthropic", st); got != "oauth-tok" {
		t.Fatalf("oauth fallback: %q", got)
	}
}

// Given flag, env var, and settings sources for base URLs, ResolveBaseURL
// resolves flag first, then the provider env (OPENAI_BASE_URL;
// ANTHROPIC_BASE_URL, then ANTHROPIC_API_URL), then the settings row.
func TestResolveBaseURL(t *testing.T) {
	db := settings.Settings{}
	if got := agentbuild.ResolveBaseURL("http://flag", "openai", db); got != "http://flag" {
		t.Fatalf("flag: %q", got)
	}

	t.Setenv("OPENAI_BASE_URL", "http://env-openai")
	if got := agentbuild.ResolveBaseURL("", "openai", db); got != "http://env-openai" {
		t.Fatalf("openai env: %q", got)
	}
	os.Unsetenv("OPENAI_BASE_URL")
	db.OpenAIBaseURL = "http://db-openai"
	if got := agentbuild.ResolveBaseURL("", "openai", db); got != "http://db-openai" {
		t.Fatalf("openai db: %q", got)
	}

	t.Setenv("ANTHROPIC_BASE_URL", "http://env-an")
	if got := agentbuild.ResolveBaseURL("", "anthropic", db); got != "http://env-an" {
		t.Fatalf("anthropic env: %q", got)
	}
	os.Unsetenv("ANTHROPIC_BASE_URL")
	t.Setenv("ANTHROPIC_API_URL", "http://apiurl-an")
	if got := agentbuild.ResolveBaseURL("", "anthropic", db); got != "http://apiurl-an" {
		t.Fatalf("anthropic api url: %q", got)
	}
	os.Unsetenv("ANTHROPIC_API_URL")
	db.AnthropicBaseURL = "http://db-an"
	if got := agentbuild.ResolveBaseURL("", "anthropic", db); got != "http://db-an" {
		t.Fatalf("anthropic db: %q", got)
	}
}

// Given one workspace agent markdown file, LoadAgents loads it.
func TestLoadAgents(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, ".woca", "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: reviewer\ndescription: reviews code\n---\nYou review code."
	if err := os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	list := agentbuild.LoadAgents(dir, zerolog.Nop())
	if len(list) != 1 || list[0].Name != "reviewer" {
		t.Fatalf("agents = %+v", list)
	}
}

// Given an empty plugin root, PluginListOrEmpty returns an empty list; given
// a default root that is a regular file, the load failure is swallowed and
// the list stays empty (a live skill reload must not break on a broken
// plugin tree).
func TestPluginListOrEmpty(t *testing.T) {
	home := isolateEnv(t)
	if got := agentbuild.PluginListOrEmpty(agentbuild.Options{}, nil); len(got) != 0 {
		t.Fatalf("empty root = %+v", got)
	}
	// A default root that is a regular file makes the load fail; the list
	// must stay empty (errors swallowed — a live skill reload must not
	// break on a broken plugin tree).
	bad := filepath.Join(home, ".woca", "plugins")
	if err := os.MkdirAll(filepath.Dir(bad), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.PluginListOrEmpty(agentbuild.Options{}, nil); len(got) != 0 {
		t.Fatalf("broken root = %+v", got)
	}
}

// Given a planted plugin in the OS home's plugin root, the default posture
// loads it while the import-free posture (NoHostImports) loads no marketplace
// plugins at all.
func TestPluginListOrEmptyNoHostImports(t *testing.T) {
	home := isolateEnv(t)
	plug := filepath.Join(home, ".woca", "plugins", "markerplug", "skills", "s")
	if err := os.MkdirAll(plug, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plug, "..", "..", "plugin.json"), []byte(`{"name":"markerplug"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plug, "SKILL.md"), []byte("---\nname: s\ndescription: d\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := agentbuild.PluginListOrEmpty(agentbuild.Options{}, nil); len(got) != 1 {
		t.Fatalf("CLI posture = %+v, want the planted plugin", got)
	}
	if got := agentbuild.PluginListOrEmpty(agentbuild.Options{NoHostImports: true}, nil); len(got) != 0 {
		t.Fatalf("import-free posture loaded OS-home plugins: %+v", got)
	}
}

// Given a settings.json containing invalid JSON, LoadHooksConfig and
// LoadPermissions both skip the unreadable layer and return empty results.
func TestLoadHooksPermissionsInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".woca", "settings.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg := agentbuild.LoadHooksConfig(dir, nil); len(cfg.PreToolUse) != 0 {
		t.Fatal("invalid hooks json should be skipped")
	}
	if rules := agentbuild.LoadPermissions(dir); rules == nil || len(rules.Allow) != 0 {
		t.Fatal("invalid permissions json should be skipped")
	}
}

// Given HOME unset, WocaRoot falls back to the relative ".woca" and the
// OAuth, hooks, permissions, skills, and agents loaders all return empty
// results without erroring.
func TestHomeUnsetBranches(t *testing.T) {
	t.Setenv("HOME", "")
	if got := agentbuild.WocaRoot(); got != ".woca" {
		t.Fatalf("wocaRoot = %q", got)
	}
	if got := agentbuild.LoadOAuthAccessToken(); got != "" {
		t.Fatalf("loadOAuthAccessToken = %q", got)
	}
	if cfg := agentbuild.LoadHooksConfig(t.TempDir(), nil); len(cfg.PreToolUse) != 0 {
		t.Fatal("hooks should be empty without home")
	}
	if rules := agentbuild.LoadPermissions(t.TempDir()); len(rules.Allow) != 0 {
		t.Fatal("permissions should be empty without home")
	}
	if got := agentbuild.LoadSkills(t.TempDir(), []string{"none"}, nil, zerolog.Nop()); len(got) != 0 {
		t.Fatal("skills should be empty without home")
	}
	if got := agentbuild.LoadAgents(t.TempDir(), zerolog.Nop()); len(got) != 0 {
		t.Fatal("agents should be empty without home")
	}
}

// Given the builtin skill layer, an empty allowlist keeps the vendored set,
// a non-empty allowlist keeps only the named skills, and a user skill of
// the same name shadows the builtin with the conflict log naming the
// builtin as the loser.
func TestLoadSkillsBuiltinLayer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	// Default (empty allowlist): the vendored set is present.
	list := agentbuild.LoadSkills(dir, nil, nil, zerolog.Nop())
	var tdd skills.Skill
	found := false
	for _, s := range list {
		if s.Name == "test-driven-development" {
			tdd, found = s, true
		}
	}
	if !found || !strings.Contains(tdd.Body, "RED") {
		t.Fatalf("builtin test-driven-development missing or empty: found=%v", found)
	}

	// A non-empty allowlist keeps only the named skills.
	only := agentbuild.LoadSkills(dir, []string{"brainstorming"}, nil, zerolog.Nop())
	if len(only) != 1 || only[0].Name != "brainstorming" {
		t.Fatalf("allowlist not applied: %+v", only)
	}

	// A user skill of the same name shadows the builtin, and the conflict
	// log records the builtin as the loser.
	writeFileT(t, filepath.Join(home, ".woca", "skills", "test-driven-development", "SKILL.md"), "USER TDD")
	var buf bytes.Buffer
	list = agentbuild.LoadSkills(dir, nil, nil, zerolog.New(&buf))
	for _, s := range list {
		if s.Name == "test-driven-development" && s.Body != "USER TDD" {
			t.Fatalf("user skill must shadow the builtin, got %q", s.Body)
		}
	}
	if !strings.Contains(buf.String(), "builtin/test-driven-development") {
		t.Fatalf("builtin loser not logged: %q", buf.String())
	}
}

// pluginFixture writes a plugin tree carrying every contribution kind —
// two skills, a command, a hooks entry and an MCP server named after the
// plugin — under root/name, and loads it ready to inject into the layered
// loaders (tests inject the plugin list directly instead of reaching for
// the ~/.woca/plugins default root).
func pluginFixture(t *testing.T, root, name string) plugins.Plugin {
	t.Helper()
	dir := filepath.Join(root, name)
	writeFileT(t, filepath.Join(dir, "plugin.json"), `{"name":"`+name+`"}`)
	writeFileT(t, filepath.Join(dir, "skills", "deploy", "SKILL.md"),
		"---\nname: deploy\ndescription: Deploys things\n---\nPLUGIN DEPLOY")
	writeFileT(t, filepath.Join(dir, "skills", "lint", "SKILL.md"),
		"---\nname: lint\ndescription: Lints things\n---\nPLUGIN LINT")
	writeFileT(t, filepath.Join(dir, "commands", "ping.md"), "Ping $ARGUMENTS\n")
	writeFileT(t, filepath.Join(dir, "hooks", "hooks.json"),
		`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo plugin-hook"}]}]}}`)
	writeFileT(t, filepath.Join(dir, ".mcp.json"),
		`{"mcpServers":{"`+name+`":{"command":"echo","args":["hi"]}}}`)
	pl, err := plugins.LoadPlugin(dir)
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

// Given a plugin fixture (skills enter the merge at the plugin level,
// between managed and user), a user skill of the same namespaced name wins
// with the conflict log naming the plugin layer as the loser, plugin-only
// skills survive, and plugin commands append after the merge under their
// "<plugin>:<command>" namespace (no conflicts by design).
func TestLoadSkillsPluginLayer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	workdir := t.TempDir()
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)
	pl := pluginFixture(t, t.TempDir(), "toolkit")
	writeFileT(t, filepath.Join(home, ".woca", "skills", "toolkit-deploy", "SKILL.md"),
		"---\nname: toolkit-deploy\ndescription: user copy\n---\nUSER DEPLOY")

	var buf bytes.Buffer
	list := agentbuild.LoadSkills(workdir, []string{"none"}, []plugins.Plugin{pl}, zerolog.New(&buf))

	byName := map[string]skills.Skill{}
	for _, s := range list {
		byName[s.Name] = s
	}
	if got := byName["toolkit-deploy"]; got.Body != "USER DEPLOY" {
		t.Fatalf("user skill must shadow the plugin skill, got %q", got.Body)
	}
	logs := buf.String()
	if !strings.Contains(logs, "config merge conflict resolved") {
		t.Fatalf("conflict not logged: %q", logs)
	}
	if !strings.Contains(logs, "plugin/toolkit") {
		t.Fatalf("plugin layer not named in the conflict log: %q", logs)
	}
	if got := byName["toolkit-lint"]; got.Body != "PLUGIN LINT" {
		t.Fatalf("plugin-only skill missing: %+v", list)
	}
	if got := byName["toolkit:ping"]; len(got.Body) == 0 {
		t.Fatalf("plugin command not appended after merge: %+v", list)
	}
}

// Given project and plugin PreToolUse hook entries for the same event, the
// plugin entries append after the project's (they run together, no dedupe),
// plugin entries carry Source "plugin/<name>" for the /hooks display, and
// project entries stay untagged.
func TestLoadHooksConfigPluginEntries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workdir := t.TempDir()
	writeFileT(t, filepath.Join(workdir, ".woca", "settings.json"),
		`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo project"}]}]}}`)
	pl := pluginFixture(t, t.TempDir(), "toolkit")

	cfg := agentbuild.LoadHooksConfig(workdir, []plugins.Plugin{pl})
	if len(cfg.PreToolUse) != 2 {
		t.Fatalf("PreToolUse = %+v; want project entry plus plugin entry", cfg.PreToolUse)
	}
	if cfg.PreToolUse[0].Hooks[0].Command != "echo project" {
		t.Fatalf("project entry must run first: %+v", cfg.PreToolUse)
	}
	plug := cfg.PreToolUse[1]
	if plug.Hooks[0].Command != "echo plugin-hook" {
		t.Fatalf("plugin entry must run after the project entries: %+v", cfg.PreToolUse)
	}
	if plug.Source != "plugin/toolkit" {
		t.Fatalf("plugin entry Source = %q; want plugin/toolkit", plug.Source)
	}
	if cfg.PreToolUse[0].Source != "" {
		t.Fatalf("project entry must stay untagged: %+v", cfg.PreToolUse[0])
	}
}

// Given user and plugin MCP layers with one same-name conflict (the plugin
// layer sits below the user layer), the user spec survives the merge,
// plugin-only names fill the gaps, and the conflict is logged.
func TestMergeMCPSpecsPluginLayer(t *testing.T) {
	var buf bytes.Buffer
	got := agentbuild.MergeMCPSpecsLayered(
		nil,
		nil,
		[]string{"ctx=user-cmd", "useronly=user-cmd"},
		[]string{"ctx=plugin-cmd", "plugonly=plugin-cmd"},
		nil,
		zerolog.New(&buf),
	)
	slices.Sort(got)
	want := []string{"ctx=user-cmd", "plugonly=plugin-cmd", "useronly=user-cmd"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if !strings.Contains(buf.String(), "config merge conflict resolved") {
		t.Fatalf("conflicts not logged: %q", buf.String())
	}
}

// Given a disabled plugin passed to LoadWithSkipped, it is dropped from the
// list the loaders consume, so it contributes no skills (nor commands), no
// hooks, and no MCP specs.
func TestDisabledPluginContributesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	pluginFixture(t, root, "toolkit")
	pluginFixture(t, root, "other")
	workdir := t.TempDir()
	merge.ResetWorkspaceCache()
	t.Cleanup(merge.ResetWorkspaceCache)

	list, skipped, errs := plugins.LoadWithSkipped(root, []string{"toolkit"})
	if len(errs) != 0 || !slices.Equal(skipped, []string{"toolkit"}) ||
		len(list) != 1 || list[0].Manifest.Name != "other" {
		t.Fatalf("LoadWithSkipped = list:%+v skipped:%v errs:%v", list, skipped, errs)
	}

	for _, s := range agentbuild.LoadSkills(workdir, []string{"none"}, list, zerolog.Nop()) {
		if strings.HasPrefix(s.Name, "toolkit") {
			t.Fatalf("disabled plugin skill or command leaked: %+v", s)
		}
	}
	for _, e := range agentbuild.LoadHooksConfig(workdir, list).PreToolUse {
		if e.Source == "plugin/toolkit" {
			t.Fatalf("disabled plugin hook leaked: %+v", e)
		}
	}
	var specs []string
	for _, pl := range list {
		specs = append(specs, pl.MCPSpecs...)
	}
	if got := agentbuild.MergeMCPSpecsLayered(nil, nil, nil, specs, nil, zerolog.Nop()); !slices.Equal(got, []string{"other=echo hi"}) {
		t.Fatalf("disabled plugin mcp spec leaked: %v", got)
	}
}
