// Command woca is the personal-edition entry point: a Go coding-agent
// harness with an explicit langgraph-style graph (model -> tools loop), a
// coding-agent tool set, hooks, permissions with human-in-the-loop
// approval, plan mode, subagents, skills, auto-compaction, and MCP — with a
// cobra CLI and zerolog logging.
//
// It bundles every frontend: the terminal UIs below plus the serve/web
// commands from internal/servefront. The enterprise role entries
// (woca-scheduler, woca-worker, woca-config, woca-tenant, woca-bridge,
// woca-edge, woca-ops) assemble from
// internal/agentbuild, internal/servefront, and internal/ee without
// linking this package's terminal frontends — this binary never links the
// enterprise tree (see make check-editions).

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/hooks"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/plugins"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/boot"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/oauth"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/relayclient"
	"github.com/projanvil/woca/internal/repl"
	"github.com/projanvil/woca/internal/sdkout"
	"github.com/projanvil/woca/internal/servefront"
	"github.com/projanvil/woca/internal/session"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/tui"
	"github.com/projanvil/woca/internal/webgui"
	webdist "github.com/projanvil/woca/web"
)

const version = "0.2.0"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	opts := &assembly.Options{}
	root := &cobra.Command{
		Use:          "woca",
		Short:        "woca is a langgraph-style coding-agent harness",
		Version:      version,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd.Context(), *opts, os.Stdin, os.Stdout, os.Stderr)
		},
	}
	// Persistent flags are inherited by subcommands (tui, serve, ...) so the
	// agent configuration can be set after the subcommand name as well.
	assembly.RegisterFlags(root.PersistentFlags(), opts)

	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the woca version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println("woca", version)
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "tui",
		Short: "Run the interactive terminal UI (bubbletea)",
		RunE: func(cmd *cobra.Command, args []string) error {
			level, err := logging.ParseLevel(opts.LogLevel)
			if err != nil {
				return err
			}
			log := logging.NewConsole(os.Stderr, level)
			ap, st, err := assembly.BuildAgent(cmd.Context(), *opts, log)
			if err != nil {
				return err
			}
			defer ap.PluginMgr.Close()
			defer ap.Agent.Close()
			cons := newConsole(ap, st)
			runErr := tui.Run(ap.Agent, nil, ap.Cfg, version, tui.WithConsole(cons), tui.WithSettingsStore(st), tui.WithSessionDir(servefront.ServeSessionDir()))
			_ = ap.Agent.RunSessionEnd(cmd.Context(), "exit")
			return runErr
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "login",
		Short: "Log in via OAuth 2.0 device flow",
		RunE: func(cmd *cobra.Command, args []string) error {
			return login(cmd.Context())
		},
	})

	// The personal edition ships the chat UI with its serve path; headless
	// API roles inject a nil Static instead (servefront.Edition.Static).
	// The personal remote relay (design 2026-09-17-personal-relay): the
	// tunnel executes against the fully-built server handler — the same
	// code path as local web traffic — and starts with the serve context
	// when a relay is configured (settings or WOCA_RELAY_URL/KEY).
	relaySvc := relayclient.NewService()
	root.AddCommand(servefront.NewServeCmdWithEdition(opts, servefront.Edition{
		Static:  webdist.DistFS(),
		Handler: relaySvc.SetHandler,
		// Local status surface (design §3.2): loopback-trust local
		// posture — these routes mount with the server's extras.
		Routes: func(mux *http.ServeMux, _ authn.Provider) {
			mux.Handle("GET /api/relay/status", relaySvc.StatusHandler())
			mux.Handle("POST /api/relay/disconnect", relaySvc.DisconnectHandler())
		},
		OnSettings: relaySvc.SetSettings,
		Start: func(ctx context.Context, _ servefront.Observability, st *settingsstore.Store, log zerolog.Logger) {
			relaySvc.Run(ctx, st, log)
		},
	}))
	root.AddCommand(newRelayCmd(relaySvc))
	root.AddCommand(newConfigCmd())
	root.AddCommand(newPluginCmd())
	root.AddCommand(newMcpAuthCmd())
	root.AddCommand(servefront.NewWebCmd())
	return root
}

// newMcpAuthCmd builds `woca mcp auth <name> <https-endpoint>`: run the MCP
// OAuth flow for an HTTP-transport server and store the token encrypted.
func newMcpAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP server utilities",
	}
	auth := &cobra.Command{
		Use:   "auth <name> <https-endpoint>",
		Short: "Authorize an MCP server via OAuth (stores the token encrypted)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dbTarget, _ := cmd.Flags().GetString("db")
			if dbTarget == "" {
				dbTarget = os.Getenv("WOCA_DB")
			}
			st, err := settingsstore.Open(dbTarget)
			if err != nil {
				return err
			}
			if st == nil {
				return fmt.Errorf("settings database disabled (--db none)")
			}
			flow := mcp.OAuthFlow{
				ServerName: args[0],
				Endpoint:   args[1],
				Client:     &http.Client{Timeout: 15 * time.Second},
				OpenBrowser: func(u string) error {
					agentbuild.OpenBrowser(u)
					return nil
				},
				SaveToken: func(token string) error {
					return st.SetSecret(mcp.McpTokenSecretPrefix+args[0]+"_token", token)
				},
			}
			fmt.Printf("Authorizing MCP server %s (%s) — a browser window should open…\n", args[0], args[1])
			if err := mcp.RunOAuth(cmd.Context(), flow); err != nil {
				return err
			}
			fmt.Println("Authorized. Connect with --mcp", args[0]+"="+args[1])
			return nil
		},
	}
	cmd.AddCommand(auth)
	return cmd
}

// newPluginCmd builds `woca plugin list|install|remove` for managing the
// plugin root (~/.woca/plugins) outside the interactive UIs. The list rows
// mirror the console's /plugins rendering, including (disabled) markers for
// plugins skipped via the disabled-plugins settings key.
func newPluginCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plugin",
		Short: "Manage plugins (skills and subagent bundles)",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List installed plugins",
		RunE: func(cmd *cobra.Command, args []string) error {
			root := plugins.DefaultRoot()
			list, skipped, errs := plugins.LoadWithSkipped(root, pluginDisabledList(cmd))
			for _, err := range errs {
				fmt.Fprintln(os.Stderr, "woca:", err)
			}
			if len(list) == 0 && len(skipped) == 0 && len(errs) == 0 {
				fmt.Println("no plugins installed (woca plugin install <path-or-git-url-or-name@marketplace>)")
				return nil
			}
			for _, p := range list {
				writePluginRow(os.Stdout, p, false)
			}
			for _, name := range skipped {
				// A skipped name may be recorded as the directory or the
				// manifest spelling; display the manifest name like the
				// enabled rows.
				p, err := plugins.LoadPlugin(filepath.Join(root, name))
				if err != nil {
					fmt.Printf("  %-18s (disabled)\n", name)
					continue
				}
				writePluginRow(os.Stdout, p, true)
			}
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "install <path-or-git-url-or-name@marketplace>",
		Short: "Install a plugin from a local path, git URL or marketplace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := plugins.Install(args[0], plugins.DefaultRoot())
			if err != nil {
				return err
			}
			fmt.Println("installed:", path)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an installed plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := plugins.Uninstall(args[0], plugins.DefaultRoot()); err != nil {
				return err
			}
			fmt.Println("removed:", args[0])
			return nil
		},
	})
	return cmd
}

// pluginDisabledList reads the disabled-plugins settings key so `woca
// plugin list` can mark skipped plugins. Same --db/WOCA_DB resolution as
// `woca config`; an unavailable settings database (--db none, open error)
// only drops the markers — the warning goes to stderr and the listing
// itself stays useful.
func pluginDisabledList(cmd *cobra.Command) []string {
	dbTarget, _ := cmd.Flags().GetString("db")
	if dbTarget == "" {
		dbTarget = os.Getenv("WOCA_DB")
	}
	st, err := settingsstore.Open(dbTarget)
	if err != nil {
		fmt.Fprintln(os.Stderr, "woca:", err)
		return nil
	}
	if st == nil {
		return nil
	}
	defer func() { _ = st.Close() }()
	return st.Load().DisabledPlugins
}

// writePluginRow renders one `woca plugin list` row, byte-identical to the
// console's /plugins row (internal/console writePluginRow) so both
// surfaces report the same contribution counts and disabled markers.
func writePluginRow(w io.Writer, p plugins.Plugin, disabled bool) {
	marker := ""
	if disabled {
		marker = " (disabled)"
	}
	fmt.Fprintf(w, "  %-18s %-8s %s (%d skills, %d agents, %d commands, %d hooks, %d MCP)%s\n",
		p.Manifest.Name, p.Manifest.Version, p.Manifest.Description,
		len(p.Skills), len(p.Agents), len(p.Commands), pluginHookEntries(p.Hooks), len(p.MCPSpecs), marker)
	for _, key := range p.Ignored {
		fmt.Fprintf(w, "    ⚠ ignored: %s\n", key)
	}
}

// pluginHookEntries counts a hooks configuration's entries across every
// event (same count the console prints per plugin row).
func pluginHookEntries(cfg hooks.Config) int {
	n := 0
	cfg.EachEvent(func(_ string, entries *[]hooks.Entry) { n += len(*entries) })
	return n
}

// newConfigCmd builds `woca config list|get|set` for managing persisted
// settings outside the interactive UIs.
func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "View or update persisted settings (stored in the woca database)",
	}
	// The --db flag is parsed at Execute time (after this constructor ran),
	// so read it off the command instead of capturing an options copy.
	open := func(cmd *cobra.Command) (*settingsstore.Store, error) {
		dbTarget, _ := cmd.Flags().GetString("db")
		if dbTarget == "" {
			dbTarget = os.Getenv("WOCA_DB")
		}
		st, err := settingsstore.Open(dbTarget)
		if err != nil {
			return nil, err
		}
		if st == nil {
			return nil, fmt.Errorf("settings database disabled (--db none)")
		}
		return st, nil
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "Show all settings (secrets masked)",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			fmt.Print(settings.Describe(st.Load(), st.HasSecret, st.Path()))
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "get <key>",
		Short: "Show one setting",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			key := args[0]
			if name, ok := settings.SecretFor(key); ok {
				if st.HasSecret(name) {
					fmt.Println("(set, encrypted)")
				} else {
					fmt.Println("(not set)")
				}
				return nil
			}
			cfg := st.Load()
			fmt.Println(settings.KeyValue(cfg, key))
			return nil
		},
	})
	setCmd := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Update a setting (API keys are encrypted at rest)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			key, value := args[0], args[1]
			if name, ok := settings.SecretFor(key); ok {
				if err := st.SetSecret(name, value); err != nil {
					return err
				}
				fmt.Printf("%s saved (encrypted)\n", key)
				return nil
			}
			cfg := st.Load()
			if err := settings.Apply(&cfg, key, value); err != nil {
				return err
			}
			if err := st.Save(cfg); err != nil {
				return err
			}
			fmt.Printf("%s saved\n", key)
			return nil
		},
	}
	cmd.AddCommand(setCmd)
	return cmd
}

// newRelayCmd builds `woca relay connect|status|disconnect` (design §3.2):
// connect persists the relay coordinates (key encrypted via the settings
// secrets mechanism), serve picks them up automatically; status reads the
// local status API; disconnect stops the live tunnel and clears the
// configuration.
func newRelayCmd(svc *relayclient.Service) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "Manage the personal remote relay (connect | status | disconnect)",
	}
	// Same --db/WOCA_DB pattern as `woca config` (parsed at Execute time).
	open := func(cmd *cobra.Command) (*settingsstore.Store, error) {
		dbTarget, _ := cmd.Flags().GetString("db")
		if dbTarget == "" {
			dbTarget = os.Getenv("WOCA_DB")
		}
		st, err := settingsstore.Open(dbTarget)
		if err != nil {
			return nil, err
		}
		if st == nil {
			return nil, fmt.Errorf("settings database disabled (--db none)")
		}
		return st, nil
	}
	serverFlag := func(sub *cobra.Command) {
		sub.Flags().String("server", "http://"+webgui.DefaultAddr, "local woca serve base URL for live status/disconnect")
	}

	connect := &cobra.Command{
		Use:   "connect",
		Short: "Connect this machine's woca to a woca-relay (persists --url and --key)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, _ := cmd.Flags().GetString("url")
			key, _ := cmd.Flags().GetString("key")
			if url == "" || key == "" {
				return fmt.Errorf("relay connect requires --url and --key")
			}
			if !strings.HasPrefix(key, relayclient.KeyPrefix) {
				return fmt.Errorf("relay keys start with %q", relayclient.KeyPrefix)
			}
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			if err := relayclient.SaveConfig(st, url, key); err != nil {
				return err
			}
			fmt.Println("relay configured — `woca serve` connects automatically (restart a running serve)")
			return nil
		},
	}
	connect.Flags().String("url", os.Getenv(relayclient.EnvRelayURL), "relay base URL, e.g. https://relay.example.com (env WOCA_RELAY_URL)")
	connect.Flags().String("key", os.Getenv(relayclient.EnvRelayKey), "wcr_ rendezvous key (env WOCA_RELAY_KEY)")
	cmd.AddCommand(connect)

	status := &cobra.Command{
		Use:   "status",
		Short: "Show the relay tunnel status (live when serve is running)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			addr, _ := cmd.Flags().GetString("server")
			if live, err := fetchRelayStatus(addr); err == nil {
				printRelayStatus(live)
				return nil
			}
			// Serve is not running (or older): fall back to the persisted
			// configuration so the answer is still useful.
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			svc.SetSettings(st)
			printRelayStatus(svc.Status())
			return nil
		},
	}
	serverFlag(status)
	cmd.AddCommand(status)

	disconnect := &cobra.Command{
		Use:   "disconnect",
		Short: "Stop the relay tunnel and clear the persisted configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := open(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			if err := relayclient.ClearConfig(st); err != nil {
				return err
			}
			// Best effort: stop the live tunnel too (serve may not run).
			addr, _ := cmd.Flags().GetString("server")
			req, err := http.NewRequest(http.MethodPost, addr+"/api/relay/disconnect", nil)
			if err == nil {
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
			fmt.Println("relay disconnected")
			return nil
		},
	}
	serverFlag(disconnect)
	cmd.AddCommand(disconnect)
	return cmd
}

// fetchRelayStatus reads the live status from a running local serve.
func fetchRelayStatus(server string) (relayclient.Status, error) {
	var st relayclient.Status
	resp, err := http.Get(server + "/api/relay/status")
	if err != nil {
		return st, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("status API: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return st, err
	}
	return st, nil
}

// printRelayStatus renders the status for terminals.
func printRelayStatus(st relayclient.Status) {
	fmt.Printf("configured: %v\n", st.Configured)
	if st.KeyPrefix != "" {
		fmt.Printf("key_prefix: %s\n", st.KeyPrefix)
	}
	fmt.Printf("connected: %v\n", st.Connected)
	if st.Generation != "" {
		fmt.Printf("generation: %s\n", st.Generation)
	}
	fmt.Printf("revoked: %v\n", st.Revoked)
	if st.LastError != "" {
		fmt.Printf("last_error: %s\n", st.LastError)
	}
	fmt.Printf("served: %d\n", st.Served)
}

// login runs the OAuth device flow and saves the token.
func login(ctx context.Context) error {
	cfg := oauth.Config{
		ClientID:       os.Getenv("WOCA_OAUTH_CLIENT_ID"),
		DeviceEndpoint: os.Getenv("WOCA_OAUTH_DEVICE_ENDPOINT"),
		TokenEndpoint:  os.Getenv("WOCA_OAUTH_TOKEN_ENDPOINT"),
	}
	if cfg.ClientID == "" || cfg.DeviceEndpoint == "" || cfg.TokenEndpoint == "" {
		return fmt.Errorf("login requires WOCA_OAUTH_CLIENT_ID, WOCA_OAUTH_DEVICE_ENDPOINT, and WOCA_OAUTH_TOKEN_ENDPOINT")
	}
	dev, err := oauth.BeginDeviceFlow(ctx, cfg)
	if err != nil {
		return err
	}
	fmt.Printf("Open %s and enter code: %s\n", dev.VerificationURI, dev.UserCode)
	tok, err := oauth.PollDeviceToken(ctx, cfg, dev, func(s string) {
		fmt.Fprintln(os.Stderr, s)
	})
	if err != nil {
		return err
	}
	dir := filepath.Join(session.DefaultDir())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), data, 0o600); err != nil {
		return err
	}
	fmt.Println("Logged in. Credentials saved to", filepath.Join(dir, "credentials.json"))
	return nil
}

func run(ctx context.Context, opts assembly.Options, stdin io.Reader, stdout, stderr io.Writer) error {
	level, err := logging.ParseLevel(opts.LogLevel)
	if err != nil {
		return err
	}
	log := logging.NewConsole(stderr, level)

	ap, st, err := assembly.BuildAgent(ctx, opts, log)
	if err != nil {
		return err
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	a, cfg := ap.Agent, ap.Cfg
	if opts.ResumeCheckpoint != "" {
		result, err := a.ResumeCheckpoint(ctx, opts.ResumeCheckpoint, opts.ResumeValue)
		if err != nil {
			return err
		}
		for _, r := range slices.Backward(result) {
			if r.Role == messages.RoleAI && r.Content != "" {
				fmt.Fprintln(stdout, r.Content)
				break
			}
		}
		return nil
	}
	if fb, err := a.RunSessionStart(ctx); err == nil && fb != "" {
		mainLog := logging.Component(log, "main")
		mainLog.Info().Str("feedback", fb).Msg("session-start hook feedback")
	}

	in := bufio.NewReader(stdin)
	interactive := opts.Prompt == ""
	handle := interruptHandler(in, interactive, stderr)

	// SDK output (--output-format json | stream-json with --prompt): machine
	// readable output instead of the human renderer.
	var sdk *sdkout.Writer
	if opts.Prompt != "" && opts.OutputFormat != "" {
		w, err := sdkout.New(opts.OutputFormat, stdout)
		if err != nil {
			return err
		}
		sdk = w
	}

	var render runner.Renderer = runner.DefaultRenderer(stdout)
	if sdk != nil {
		render = sdk.Step
	}
	r := runner.New(a, handle, render)
	r.RenderSummary = runner.DefaultSummaryRenderer(stdout)
	if sdk != nil {
		r.RenderSummary = nil
	}
	r.TokenBudget = turnTokenBudgetFromEnv()

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Load resume history if requested.
	var history []messages.Message
	if opts.Resume != "" {
		path := opts.Resume
		if path == "last" {
			path = filepath.Join(session.DefaultDir(), "last-session.jsonl")
		}
		st, err := session.LoadState(path)
		if err != nil {
			return fmt.Errorf("resume: %w", err)
		}
		if len(st.Messages) == 0 {
			// Fall back to the legacy JSONL transcript format.
			loaded, err := session.Load(path)
			if err != nil {
				return fmt.Errorf("resume: %w", err)
			}
			st.Messages = loaded
		}
		history = stripSystem(st.Messages)
		a.SetPlanMode(st.PlanMode)
		a.SetTodos(todosFromSession(st.Todos))
		a.SetTasks(tasksFromSession(st.Tasks))
	}

	if opts.Prompt != "" {
		history = append(history, messages.Human(submitHooks(ctx, a, opts.Prompt)))
		result, err := r.Run(ctx, history)
		if sdk != nil {
			turns := 1
			for _, m := range stripSystem(result) {
				if m.Role == messages.RoleTool {
					turns++
				}
			}
			sdk.Final(result, a.Usage(), cfg.Model, turns, err)
		}
		if endErr := a.RunSessionEnd(ctx, "oneshot"); endErr != nil && err == nil {
			err = endErr
		}
		// Durable checkpoints: tell the user how to resume this turn later
		// (the thread id is the resume key; the legacy file-name discovery
		// died with the per-thread JSON saver).
		if opts.CheckpointDir != "" {
			if thread := a.LastThreadID(); thread != "" {
				fmt.Fprintf(stderr, "checkpoint thread: %s\n", thread)
			}
		}
		return err
	}

	// Interactive REPL with a slash-command registry.
	cons := newConsole(ap, st)

	// Interactive: launch the TUI on a terminal, else fall back to the plain
	// line-based REPL (piped input / tests).
	if isTerminal(stdin) {
		// Terminal REPL: banner + one ready line, mirroring serve's boot
		// choreography (internal/boot). The line REPL below skips the
		// banner — piped consumers read stdout.
		boot.Banner(stderr)
		fmt.Fprintln(stderr, " · agent ready  —  model "+cfg.Model+", workspace "+cfg.WorkDir)
		err := tui.Run(a, history, cfg, version, tui.WithConsole(cons), tui.WithSettingsStore(st), tui.WithSessionDir(servefront.ServeSessionDir()))
		_ = a.RunSessionEnd(context.Background(), "exit")
		fmt.Fprintln(stderr, " · woca exited cleanly")
		return err
	}
	// Auto-wake policy for the line REPL's idle-notification continuation.
	// Load is nil-safe: a nil store (embedders without settings) yields the
	// design defaults, wake on with the default chain budget.
	wake := ap.Settings.Load()
	loop := newREPLLoop(r, history, in, stdout, stderr, a, cons, wake.AutoWake, wake.AutoWakeLimit)
	return loop.Loop(ctx)
}

// newConsole builds the shared slash-command layer used by both the TUI and
// the line REPL, including the on-demand web GUI (/web) and settings (/settings).
func newConsole(ap *agentbuild.App, st *settingsstore.Store) *console.Console {
	a, cfg := ap.Agent, ap.Cfg
	// The TUI's embedded web UI starts from the shared base config — the
	// same fields the serve path assembles from — and adds only its
	// specifics: the embedded frontend. agentbuild stays webdist-free so
	// headless roles never link the chat UI, hence Static is wired here.
	webCfg := assembly.BaseServerConfig(ap, st)
	webCfg.Static = webdist.DistFS()
	web := webgui.New(webCfg)
	factory := func(name string) (language.ChatModel, error) {
		c := cfg
		// Re-resolve credentials so a provider/baseURL/key change made via
		// /settings applies to subsequent /model switches in the same session.
		dbSettings := ap.Settings.Load()
		provider := string(c.Provider)
		if ap.Opts.Provider == "" {
			provider = dbSettings.Provider
		}
		c.Provider = config.Provider(provider)
		c.APIKey = agentbuild.ResolveKey(ap.Opts.APIKey, provider, ap.Settings)
		c.BaseURL = agentbuild.ResolveBaseURL(ap.Opts.BaseURL, provider, dbSettings)
		c.Model = name
		return config.BuildModel(c)
	}
	return console.New(console.Deps{
		Agent:        a,
		Cfg:          &cfg,
		Web:          web,
		ModelFactory: factory,
		Version:      version,
		OpenBrowser:  agentbuild.OpenBrowser,
		Settings:     st,
		MemoryEngine: ap.MemEngine,
		MemoryWorkspace: func() string {
			return a.MemoryWorkspace()
		},
		RebuildMemory: func() error {
			return ap.RebuildMemory()
		},
		RebuildModel: func() error {
			return ap.RebuildModel()
		},
		CfgLive:           func() config.Config { return ap.CurrentCfg() },
		SetThinkingBudget: ap.SetThinkingBudget,
		Quota:             ap.FetchQuota,
		ApplyTheme:        tui.SetTheme,
		SetVimModeToggle: func() bool {
			tui.SetVimMode(!tui.VimMode())
			return tui.VimMode()
		},
	})
}

// submitHooks runs UserPromptSubmit hooks and prepends their feedback.
func submitHooks(ctx context.Context, a *agent.Agent, prompt string) string {
	if fb, err := a.RunUserPromptSubmit(ctx, prompt); err == nil && fb != "" {
		return fb + "\n\n" + prompt
	}
	return prompt
}

// isTerminal reports whether r is an interactive terminal (has an Fd and is a
// TTY).
func isTerminal(r io.Reader) bool {
	f, ok := r.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// replLoop is the interactive read-eval loop.
type replLoop struct {
	r       *runner.Runner
	history []messages.Message
	editor  *repl.Editor
	stdout  io.Writer
	stderr  io.Writer
	cons    *console.Console
	agent   *agent.Agent
	hist    *repl.History
	// wakeEnabled gates the idle-notification continuation; wakeLimit caps
	// the chained continuation runs one submit may start (0 = unlimited).
	wakeEnabled bool
	wakeLimit   int
}

func newREPLLoop(r *runner.Runner, history []messages.Message, stdin io.Reader, stdout, stderr io.Writer, a *agent.Agent, cons *console.Console, wakeEnabled bool, wakeLimit int) *replLoop {
	hist := &repl.History{}
	return &replLoop{r: r, history: history, editor: repl.NewEditor(stdin, stdout, hist), stdout: stdout, stderr: stderr, cons: cons, agent: a, hist: hist, wakeEnabled: wakeEnabled, wakeLimit: wakeLimit}
}

func (r *replLoop) Loop(ctx context.Context) error {
	for {
		line, err := r.editor.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			continue // Ctrl-C: reprompt
		}
		action := repl.Parse(line)
		switch action.Kind {
		case repl.KindQuit:
			endSession(ctx, r.history, r.agent)
			return nil
		case repl.KindCommand:
			session := &console.Session{History: r.history}
			res, err := r.cons.Execute(ctx, action.Text, action.Args, session)
			if err != nil {
				fmt.Fprintln(r.stderr, "woca:", err)
				continue
			}
			r.history = session.History
			if res.Output != "" {
				fmt.Fprint(r.stdout, res.Output)
			}
			if res.Exit {
				endSession(ctx, r.history, r.agent)
				return nil
			}
			if res.Prompt != "" {
				// /init-style commands hand back a prompt to submit as a full
				// user turn.
				r.submit(ctx, res.Prompt)
			}
		case repl.KindShell:
			out := repl.RunShell(action.Text)
			fmt.Fprint(r.stdout, out)
			r.history = append(r.history, messages.Human(repl.ShellFeed(action.Text, out)))
		default: // KindPrompt
			r.submit(ctx, submitHooks(ctx, r.agent, action.Text))
		}
	}
	endSession(ctx, r.history, r.agent)
	return nil
}

// submit appends a user message and runs one agent turn, keeping the history
// in sync on both success and failure. After a successful run it delivers, as
// chained continuation turns, any notifications that queued while the turn
// was busy or finishing (a background shell or task completion, a cron
// firing) — otherwise they would sit in the agent's queue until the next
// typed prompt. Continuations bypass submitHooks: the input is
// machine-generated, not a user prompt.
func (r *replLoop) submit(ctx context.Context, text string) {
	r.history = append(r.history, messages.Human(text))
	result, err := r.r.Run(ctx, r.history)
	if err != nil {
		fmt.Fprintln(r.stderr, "woca:", err)
		r.history = r.history[:len(r.history)-1]
		return
	}
	r.history = stripSystem(result)
	if !r.wakeEnabled {
		return
	}
	for i := 0; r.wakeLimit <= 0 || i < r.wakeLimit; i++ {
		// Wake-worthy items only: a Quiet notification (a user stop, D1)
		// waits for the next typed prompt instead of continuing the turn.
		if r.agent.WakeableCountFor("") == 0 {
			break
		}
		fmt.Fprintln(r.stdout, "\x1b[2m⏵ background notification\x1b[0m")
		items := r.agent.DrainQueuedInputsFor("")
		if len(items) == 0 {
			break
		}
		r.history = append(r.history, agent.CoalesceQueuedInputs(items))
		result, err := r.r.Run(ctx, r.history)
		if err != nil {
			fmt.Fprintln(r.stderr, "woca:", err)
			r.history = r.history[:len(r.history)-1]
			return
		}
		r.history = stripSystem(result)
	}
}

// turnTokenBudgetFromEnv resolves WOCA_TURN_TOKEN_BUDGET: the per-turn
// output-token budget for auto-continue (e.g. a 500k budget).
// Unset, empty, or non-positive disables it — normal turns end naturally.
func turnTokenBudgetFromEnv() int {
	v := strings.TrimSpace(os.Getenv("WOCA_TURN_TOKEN_BUDGET"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// interruptHandler resolves graph pauses in interactive mode and
// auto-denies in one-shot mode. A pause carries one card per pending
// interrupt (the main approval envelope and/or each paused subagent
// child): one y/n exchange per card; several pending cards answer as one
// NS-keyed map.
func interruptHandler(stdin *bufio.Reader, interactive bool, stderr io.Writer) runner.InterruptHandler {
	answerCard := func(card agent.PauseCard, header string) (any, error) {
		switch v := card.Value.(type) {
		case agent.ApprovalRequest:
			// The Task-5 ask envelope: print each ask, answer per-ask, and
			// build one ApprovalAnswer for the whole batch. Non-interactive
			// runs fail closed (deny everything, empty ask_user answers).
			if header != "" {
				fmt.Fprintln(stderr, header)
			}
			decisions := make(map[string]agent.AskDecision, len(v.Asks))
			for _, ask := range v.Asks {
				switch ask.ToolName {
				case "AskUserQuestion":
					for i, q := range ask.Questions {
						fmt.Fprintf(stderr, "\n%s", tools.FormatQuestion(i, q))
					}
					if !interactive {
						decisions[ask.CallID] = agent.AskDecision{Outcome: agent.OutcomeAllow, Answers: nil}
						continue
					}
					answers := make([]string, 0, len(ask.Questions))
					for i, q := range ask.Questions {
						fmt.Fprintf(stderr, "  Answer %d%s: ", i+1, multiHint(q.MultiSelect))
						line, err := stdin.ReadString('\n')
						if err != nil {
							answers = append(answers, "")
							continue
						}
						answers = append(answers, strings.TrimSpace(line))
					}
					decisions[ask.CallID] = agent.AskDecision{Outcome: agent.OutcomeAllow, Answers: answers}
				case "ExitPlanMode":
					fmt.Fprintln(stderr, "\nPlan proposed for approval:")
					if ask.Plan != "" {
						fmt.Fprintln(stderr, ask.Plan)
					}
					if !interactive {
						decisions[ask.CallID] = agent.AskDecision{Outcome: agent.OutcomeDeny}
						continue
					}
					fmt.Fprint(stderr, "  Approve plan? [y/N] ")
					decisions[ask.CallID] = yesNoDecision(readYesNo(stdin))
				default:
					origin := ""
					if ask.Origin != agent.OriginMain {
						origin = fmt.Sprintf(" (subagent %s)", ask.Origin)
					}
					fmt.Fprintf(stderr, "\nPermission requested%s: %s — %s\n", origin, ask.ToolName, ask.Reason)
					if !interactive {
						fmt.Fprintln(stderr, "  (non-interactive: denied; use --dangerously-skip-permissions or --accept-edits to allow)")
						decisions[ask.CallID] = agent.AskDecision{Outcome: agent.OutcomeDeny}
						continue
					}
					fmt.Fprint(stderr, "  Allow? [y/N] ")
					decisions[ask.CallID] = yesNoDecision(readYesNo(stdin))
				}
			}
			return agent.ApprovalAnswer{Decisions: decisions}, nil

		case agent.PermissionRequest:
			fmt.Fprintf(stderr, "\nPermission requested: %s — %s\n", v.ToolName, v.Reason)
			if !interactive {
				fmt.Fprintln(stderr, "  (non-interactive: denied; use --dangerously-skip-permissions or --accept-edits to allow)")
				return "n", nil
			}
			fmt.Fprint(stderr, "  Allow? [y/N] ")
			return readYesNo(stdin)

		case agent.SubagentInterrupt:
			fmt.Fprintf(stderr, "\nSubagent %q requests permission: %s — %s\n", v.Subagent, v.Inner.ToolName, v.Inner.Reason)
			if !interactive {
				fmt.Fprintln(stderr, "  (non-interactive: denied; use --dangerously-skip-permissions or --accept-edits to allow)")
				return "n", nil
			}
			fmt.Fprint(stderr, "  Allow? [y/N] ")
			return readYesNo(stdin)

		case agent.AskUserRequest:
			for i, q := range v.Questions {
				fmt.Fprintf(stderr, "\n%s", tools.FormatQuestion(i, q))
			}
			if !interactive {
				return agent.AskUserAnswer{}, nil
			}
			answers := make([]string, 0, len(v.Questions))
			for i, q := range v.Questions {
				fmt.Fprintf(stderr, "  Answer %d%s: ", i+1, multiHint(q.MultiSelect))
				line, err := stdin.ReadString('\n')
				if err != nil {
					answers = append(answers, "")
					continue
				}
				answers = append(answers, strings.TrimSpace(line))
			}
			return agent.AskUserAnswer{Answers: answers}, nil

		case agent.PlanApprovalRequest:
			fmt.Fprintln(stderr, "\nPlan proposed for approval:")
			if v.Plan != "" {
				fmt.Fprintln(stderr, v.Plan)
			}
			if !interactive {
				return "n", nil
			}
			fmt.Fprint(stderr, "  Approve plan? [y/N] ")
			return readYesNo(stdin)

		default:
			return nil, fmt.Errorf("unknown interrupt value %T", card.Value)
		}
	}
	return func(_ context.Context, cards []agent.PauseCard) (any, error) {
		if len(cards) == 1 {
			return answerCard(cards[0], "")
		}
		out := make(map[string]any, len(cards))
		for i, card := range cards {
			header := fmt.Sprintf("\n[approval %d/%d]", i+1, len(cards))
			v, err := answerCard(card, header)
			if err != nil {
				return nil, err
			}
			out[agent.CardKey(card)] = v
		}
		return out, nil
	}
}

func multiHint(multi bool) string {
	if multi {
		return " (comma-separated)"
	}
	return ""
}

func readYesNo(stdin *bufio.Reader) (any, error) {
	line, err := stdin.ReadString('\n')
	if err != nil {
		return "n", nil
	}
	line = strings.TrimSpace(strings.ToLower(line))
	if line == "" {
		line = "n"
	}
	return line, nil
}

// yesNoDecision converts a readYesNo result into an ask decision.
func yesNoDecision(v any, _ error) agent.AskDecision {
	outcome := agent.OutcomeDeny
	if s, ok := v.(string); ok && (s == "y" || s == "yes") {
		outcome = agent.OutcomeAllow
	}
	return agent.AskDecision{Outcome: outcome, Grant: agent.GrantNone}
}

// endSession persists the last-session snapshot and runs SessionEnd hooks.
func endSession(ctx context.Context, history []messages.Message, a *agent.Agent) {
	saveLastSession(history, a)
	if a != nil {
		_ = a.RunSessionEnd(ctx, "exit")
	}
}

func saveLastSession(history []messages.Message, a *agent.Agent) {
	if len(history) == 0 && a == nil {
		return
	}
	path := filepath.Join(session.DefaultDir(), "last-session.jsonl")
	st := session.State{Messages: history}
	if a != nil {
		st.PlanMode = a.PlanMode()
		st.Todos = todosToSession(a.Todos())
		st.Tasks = tasksToSession(a.Tasks())
	}
	if err := session.SaveState(path, st); err != nil {
		fmt.Fprintf(os.Stderr, "woca: save session: %v\n", err)
	}
}

// todosToSession maps agent todos to the persisted session representation.
func todosToSession(todos []tools.Todo) []session.Todo {
	out := make([]session.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, session.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}

// todosFromSession maps persisted todos back to agent todos.
func todosFromSession(todos []session.Todo) []tools.Todo {
	out := make([]tools.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, tools.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}

// tasksToSession maps agent tasks to the persisted session representation.
func tasksToSession(tasks []agent.TaskRecord) []session.Task {
	out := make([]session.Task, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, session.Task{ID: t.ID, Subject: t.Subject, Description: t.Description, Status: string(t.Status)})
	}
	return out
}

// tasksFromSession maps persisted tasks back to agent tasks.
func tasksFromSession(tasks []session.Task) []agent.TaskRecord {
	out := make([]agent.TaskRecord, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, agent.TaskRecord{ID: t.ID, Subject: t.Subject, Description: t.Description, Status: agent.TaskRecordStatus(t.Status)})
	}
	return out
}

func stripSystem(msgs []messages.Message) []messages.Message {
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role != messages.RoleSystem {
			out = append(out, m)
		}
	}
	return out
}
