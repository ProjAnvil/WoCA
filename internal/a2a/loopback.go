package a2a

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"strings"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/logging"
	wirea2a "github.com/projanvil/woca/partners/net/a2a"
	"github.com/rs/zerolog"
)

// LoopbackHandler builds the A2A wire face for the whole side-agent fleet:
// one card ("woca side agents") whose skills are the union of the workspace
// cards, one JSON-RPC endpoint delegating to the capability's executor. The
// request's metadata["workspace"] selects the target — a request without it
// is refused with an explicit error, never routed by guesswork.
//
// The executor resolves the capability at REQUEST time, so mounting before
// Store is safe. cardURL is what the card advertises (the host's own base
// URL + mount path).
func LoopbackHandler(cap *enginea2a.Capability, cardURL string, log zerolog.Logger) (http.Handler, error) {
	// The wire face attributes its lines to the a2a component.
	log = logging.Component(log, "a2a")
	card := enginea2a.AgentCard{
		Name:        "woca-side-agents",
		Description: "The side agents of this woca server's workspaces",
		URL:         cardURL,
		Streaming:   true,
	}
	if _, cards := cap.Get(); cards != nil {
		card.Skills = fleetCardSkills(cards)
	}
	return wirea2a.NewJSONRPCServer(card, &fleetExecutor{cap: cap, log: log})
}

// fleetCardSkills unions every workspace card's skills for the fleet card.
func fleetCardSkills(cards []enginea2a.AgentCard) []enginea2a.Skill {
	var out []enginea2a.Skill
	for _, c := range cards {
		out = append(out, c.Skills...)
	}
	return out
}

// fleetExecutor adapts the fleet endpoint onto the capability's executor:
// it resolves the workspace selector and forwards. The capability's
// delegate tool (engine/a2a.Toolset) uses the same metadata contract.
type fleetExecutor struct {
	cap *enginea2a.Capability
	log zerolog.Logger
}

func (f *fleetExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	exec, cards := f.cap.Get()
	if exec == nil || cards == nil {
		return refuse("agent delegation is unavailable (no capability stored)")
	}
	selector := strings.TrimSpace(req.Metadata["workspace"])
	if selector == "" {
		return refuse("metadata.workspace is required: name the target workspace (see the card's skills)")
	}
	if !knownCard(cards, selector) {
		return refuse(fmt.Sprintf("unknown workspace %q", selector))
	}
	return exec.Handle(ctx, req)
}

func (f *fleetExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	exec, _ := f.cap.Get()
	if exec == nil {
		return refuse("agent delegation is unavailable (no capability stored)")
	}
	return exec.Cancel(ctx, taskID)
}

// knownCard reports whether a selector matches one of the fleet's cards by
// name (case-insensitive). Path resolution happens inside the executor.
func knownCard(cards []enginea2a.AgentCard, selector string) bool {
	for _, c := range cards {
		if strings.EqualFold(c.Name, selector) {
			return true
		}
	}
	// tolerate a basename or path-suffix spelling of a card's workspace
	trimmed := strings.Trim(strings.ToLower(strings.TrimPrefix(selector, "/")), "/")
	for _, c := range cards {
		if strings.HasSuffix(strings.ToLower(c.Name), trimmed) {
			return true
		}
	}
	return false
}

// refuse builds a single-event rejection sequence (no task was created).
func refuse(reason string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: %s", reason))
	}
}
