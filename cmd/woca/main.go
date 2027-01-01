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
	"errors"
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

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/relayclient"
	"github.com/projanvil/woca/internal/sdkout"
	"github.com/projanvil/woca/internal/servefront"
	"github.com/projanvil/woca/internal/session"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	webdist "github.com/projanvil/woca/web"
)

const version = "0.3.0"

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
	// Persistent flags are inherited by subcommands (serve, ...) so the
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

	ap, _, err := assembly.BuildAgent(ctx, opts, log)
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
	// One-shot only: pauses auto-deny (the interactive y/n forms died with
	// the terminal UIs; HITL lives in the serve chat now).
	handle := interruptHandler(in, false, stderr)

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

	// The interactive terminal forms (TUI, line REPL, their slash-command
	// console) are gone: the chat UI lives behind `woca serve`, and the
	// headless path is --prompt (with --output-format for machine readers).
	fmt.Fprintln(stderr, "woca: no prompt given")
	fmt.Fprintln(stderr, "start the chat UI:   woca serve")
	fmt.Fprintln(stderr, "one-shot headless:   woca --prompt \"...\" [--output-format json]")
	fmt.Fprintln(stderr, "resume a checkpoint: woca --resume-checkpoint <thread>")
	return errors.New("no prompt given: use `woca serve` or --prompt")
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
