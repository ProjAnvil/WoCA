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
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/boot"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/relayclient"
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
