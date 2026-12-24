// a2a/tools.go builds the A2A delegation tool family — list_agents,
// get_agent_card, delegate — bound to a capability's peer agent cards.

package a2a

import (
	"context"
	"encoding/json"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/engine/tracing"
)

// Toolset returns the delegation tool family bound to a capability:
// list_agents and get_agent_card (discovery) and delegate (the task face).
// They are host-injected first-class tools — not remote-tool proxies — so
// they carry no a2a__ prefix. The family is the fixed face of A2A
// capability; what varies (targets, execution) lives behind the
// capability's stored executor.
func (c *Capability) Toolset() []coretools.Tool {
	return []coretools.Tool{
		tools.MustTool(coretools.FromFunc("list_agents", listAgentsDescription,
			func(ctx context.Context, args listArgs) (coretools.Result, error) {
				_, cards := c.Get()
				if cards == nil {
					return unavailable(), nil
				}
				return coretools.Result{Content: renderCards(matchCards(cards, args.Query))}, nil
			})),
		tools.MustTool(coretools.FromFunc("get_agent_card", getAgentCardDescription,
			func(ctx context.Context, args listArgs) (coretools.Result, error) {
				card, ok := c.card(args.CardName)
				if !ok {
					if _, cards := c.Get(); cards == nil {
						return unavailable(), nil
					}
					return coretools.Result{Content: "Error: no agent card named " + args.CardName}, nil
				}
				return coretools.Result{Content: renderCards([]AgentCard{card})}, nil
			})),
		tools.MustTool(coretools.FromFunc("delegate", delegateDescription,
			func(ctx context.Context, args delegateArgs) (coretools.Result, error) {
				exec, cards := c.Get()
				if exec == nil || cards == nil {
					return unavailable(), nil
				}
				if _, ok := c.card(args.Workspace); !ok {
					return coretools.Result{Content: "Error: unknown agent " + args.Workspace + " — call list_agents for the known peers"}, nil
				}
				if strings.TrimSpace(args.Message) == "" {
					return coretools.Result{Content: "Error: delegate requires a message"}, nil
				}
				req := &TaskRequest{
					Caller:   callerFromCtx(ctx),
					Message:  args.Message,
					Metadata: map[string]string{"workspace": args.Workspace},
				}
				var last Task
				for ev, err := range exec.Handle(ctx, req) {
					if err != nil {
						return coretools.Result{Content: "Error: " + err.Error()}, nil
					}
					last = ev.Task
				}
				switch last.State {
				case TaskCompleted:
					if last.StatusMessage == "" {
						return coretools.Result{Content: "(target finished without a reply)"}, nil
					}
					return coretools.Result{Content: last.StatusMessage}, nil
				case TaskInputRequired:
					return coretools.Result{Content: "Target is waiting for input in its session (" + last.StatusMessage + ")"}, nil
				case "":
					return coretools.Result{Content: "Error: delegation did not reach a terminal state (cancelled or timed out)"}, nil
				default:
					return coretools.Result{Content: "Error: delegation ended " + string(last.State) + ": " + last.StatusMessage}, nil
				}
			})),
	}
}

type listArgs struct {
	Query    string `json:"query,omitempty"`
	CardName string `json:"card_name,omitempty"`
}

type delegateArgs struct {
	Workspace string `json:"workspace"`
	Message   string `json:"message"`
}

const listAgentsDescription = `List the peer agents this agent can delegate work to through the delegate tool.

Each entry is a card: the peer's display name and its declared skills (what kind of work it advertises). Pass query to filter by name or skill; omit it to list all.`

const getAgentCardDescription = `Read one peer agent's full card: its skills with descriptions and tags. Use it after list_agents to pick the right peer for a delegation.`

const delegateDescription = `Delegate a task to a peer agent. The target runs the task in its own session and this call returns its final reply.

workspace is the peer's name as listed by list_agents; message is the task, written as a complete, self-contained instruction (the target sees no other context from this session). The call blocks until the target finishes, is suspended waiting for input (answer it in that session's chat view), or the tool times out.

Delegation is permissioned: each call passes the workspace tool policy.`

// callerFromCtx identifies the calling session from the run scope; the
// executor (which knows the host) may enrich it into a workspace identity.
func callerFromCtx(ctx context.Context) string {
	if scope, ok := tracing.RunFrom(ctx); ok {
		return "session:" + scope.SessionID
	}
	return ""
}

func unavailable() coretools.Result {
	return coretools.Result{Content: "Error: agent delegation is unavailable in this deployment (no A2A capability stored)"}
}

// matchCards filters cards by a case-insensitive substring over name and
// skill fields; an empty query matches everything.
func matchCards(cards []AgentCard, query string) []AgentCard {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return cards
	}
	var out []AgentCard
	for _, c := range cards {
		if cardMatches(c, q) {
			out = append(out, c)
		}
	}
	return out
}

func cardMatches(c AgentCard, q string) bool {
	if strings.Contains(strings.ToLower(c.Name), q) {
		return true
	}
	for _, s := range c.Skills {
		if strings.Contains(strings.ToLower(s.Name), q) ||
			strings.Contains(strings.ToLower(s.ID), q) ||
			strings.Contains(strings.ToLower(s.Description), q) {
			return true
		}
		for _, t := range s.Tags {
			if strings.Contains(strings.ToLower(t), q) {
				return true
			}
		}
	}
	return false
}

// renderCards renders cards as compact JSON — the tool-facing shape agents
// parse most reliably.
func renderCards(cards []AgentCard) string {
	if len(cards) == 0 {
		return "no peer agents matched"
	}
	b, _ := json.MarshalIndent(cards, "", "  ")
	return string(b)
}
