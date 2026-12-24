// replcmd.go is the plain line-REPL machinery: the read-eval loop behind
// the run() driver, the Ctrl-C interrupt handler with its approval
// envelope, and the token-budget env knob.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/repl"
)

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
