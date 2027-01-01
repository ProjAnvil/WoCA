// runhelpers.go carries the one-shot run path's interrupt and budget
// helpers (formerly the REPL machinery's tail): --prompt turns still need
// pause resolution and the per-turn token budget knob.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/runner"
	"github.com/projanvil/woca/engine/tools"
)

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
