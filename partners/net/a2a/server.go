// Package a2a is the partners battery for the A2A wire face: the
// a2a-go SDK adaptation behind the engine's transport-neutral Executor
// seam. Hosts that want the wire face require this domain; hosts that stay
// in-process (the engine semantics alone) never see the SDK, and binaries
// link only what they import.
//
// Only the JSON-RPC binding lives in this package — imports_test pins the
// grpc runtime out of it. The gRPC binding is the sibling grpc package,
// imported (and paid for) by host choice.

package a2a

import (
	"fmt"
	"net/http"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/partners/net/internal/sdkexec"
)

// NewJSONRPCServer builds the wire-facing A2A JSON-RPC endpoint for one
// agent. The returned handler serves the invoke route at "/" and the agent
// card at a2asrv.WellKnownAgentCardPath; the host mounts it wherever it
// chooses (loopback listener, bridge route) and owns its lifecycle — no
// port is opened here.
//
// Streaming is advertised when card.Streaming is set; message/stream
// requests then relay the executor's event sequence as status/artifact
// updates.
func NewJSONRPCServer(card enginea2a.AgentCard, exec enginea2a.Executor) (http.Handler, error) {
	if card.Name == "" {
		return nil, fmt.Errorf("a2a: agent card needs a name")
	}
	wireCard := &sdk.AgentCard{
		Name:                card.Name,
		Description:         card.Description,
		SupportedInterfaces: []*sdk.AgentInterface{sdk.NewAgentInterface(card.URL, sdk.TransportProtocolJSONRPC)},
		DefaultInputModes:   []string{"text/plain"},
		DefaultOutputModes:  []string{"text/plain"},
		Capabilities:        sdk.AgentCapabilities{Streaming: card.Streaming},
	}
	for _, s := range card.Skills {
		wireCard.Skills = append(wireCard.Skills, sdk.AgentSkill{
			ID:          s.ID,
			Name:        s.Name,
			Description: s.Description,
			Tags:        s.Tags,
		})
	}

	mux := http.NewServeMux()
	mux.Handle("/", a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(sdkexec.New(exec))))
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(wireCard))
	return mux, nil
}
