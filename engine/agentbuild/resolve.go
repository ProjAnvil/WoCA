// resolve.go carries BuildAgent's resolution helpers: the permission-mode
// and provider-credential flag precedence (flag → env → settings → OAuth),
// the claude-env import/sync pair, the browser opener and the host-root
// paths. The assembly itself lives in build.go.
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

	"github.com/projanvil/woca/engine/claudeenv"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/plugins"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/skills"
)

// wocaRoot returns ~/.woca (best-effort; ".woca" relative when the home
// directory can't be resolved).
func WocaRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".woca"
	}
	return filepath.Join(home, ".woca")
}

// managedSettingsPath resolves the enterprise managed-settings file: flag →
// env → /etc/woca/managed-settings.json when present.
func ManagedSettingsPath(flagValue string) string {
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
func ResolveMode(mode string, skipPerms, acceptEdits, readOnly, plan bool) config.PermissionMode {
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
	default:
		if v := os.Getenv("ANTHROPIC_API_KEY"); v != "" {
			return v
		}
		if v := st.GetSecret(settings.SecretAnthropicAPIKey); v != "" {
			return v
		}
	}
	// Fall back to the OAuth token saved by `woca login`.
	return LoadOAuthAccessToken()
}

// loadOAuthAccessToken reads the access_token from ~/.woca/credentials.json.
func LoadOAuthAccessToken() string {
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
func ClaudeMCPStartupSpecs(root string, selected []string) ([]string, error) {
	if len(selected) > 0 {
		return SyncMCPConfig(root, selected)
	}
	return claudeenv.LoadMCPConfig(root)
}

// syncMCPConfig filters ~/.claude.json's global servers down to the selection
// and always rewrites ~/.woca/mcp.json — unchecking everything clears it.
func SyncMCPConfig(root string, selected []string) ([]string, error) {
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
	root := WocaRoot()
	if _, err := claudeenv.SyncSkills(root, skills); err != nil {
		return err
	}
	// Always rewrite mcp.json so unchecking everything disconnects the servers
	// at the next start.
	if _, err := SyncMCPConfig(root, mcp); err != nil {
		return err
	}
	// Live skill reload: loadSkills folds the plugin layer in (plugin
	// skills merge at their level, commands append). The capability-gated
	// exclusions ride the build's snapshot (App.skillExcludes) so a reload
	// can never resurrect a skill whose tool the assembled toolset lacks.
	ap.Agent.SetSkills(ap.SkillList())
	return nil
}

// SkillList composes the live skill layers the way the build and the
// claude-env reload both do: user and workspace layers fold over the
// plugin and builtin layers, with the capability-gated builtin exclusions
// from the build's snapshot applied. Hosts and tests read the effective
// list through here — the same composition the running agent last saw.
func (ap *App) SkillList() []skills.Skill {
	return LoadSkills(ap.Workdir, ap.Settings.Load().BuiltinSkills, PluginListOrEmpty(ap.Opts, ap.Settings), ap.Log, ap.skillExcludes...)
}

// PluginListOrEmpty loads the enabled marketplace plugins (the
// disabled-plugins setting skips whole plugins), swallowing errors: a
// broken plugin tree must not break a live skill reload. BuildAgent
// surfaces load errors via plugins.LoadWithSkipped directly. The root
// follows the build's host posture (opts): the OS home in the CLI
// posture, the config root under WithConfigRoot, and none at all under
// WithoutHostImports.
func PluginListOrEmpty(opts Options, st settings.Source) []plugins.Plugin {
	root := resolveHostEnv(&opts).pluginsRoot()
	if root == "" {
		return nil
	}
	var disabled []string
	if st != nil {
		disabled = st.Load().DisabledPlugins
	}
	list, _, _ := plugins.LoadWithSkipped(root, disabled)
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
