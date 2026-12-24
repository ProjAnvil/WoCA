// Package grpc is the A2A gRPC binding: the same engine Executor semantics
// as the JSON-RPC sibling, adapted onto the SDK's gRPC transport. Hosts
// import this package by choice — it links the gRPC runtime (~9 MB) that
// the JSON-RPC package deliberately avoids. Client side, dial a peer with
// the SDK's own one-liner:
//
//	a2aclient.NewFromCard(ctx, card, a2agrpc.WithGRPCTransport(grpc.WithInsecure()))

package grpc

import (
	"fmt"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/partners/net/internal/sdkexec"
)

// NewGRPCHandler adapts an Executor onto the gRPC binding. The returned
// handler registers with a grpc.Server the host owns and lifetime-manages
// (RegisterWith); no listener is opened here. Serve the agent card
// alongside over HTTP — the same card the JSON-RPC constructor would emit,
// with card.URL pointing at the gRPC endpoint.
func NewGRPCHandler(card enginea2a.AgentCard, exec enginea2a.Executor) (*a2agrpc.Handler, error) {
	if card.Name == "" {
		return nil, fmt.Errorf("a2a/grpc: agent card needs a name")
	}
	wireCard := &sdk.AgentCard{
		Name:                card.Name,
		Description:         card.Description,
		SupportedInterfaces: []*sdk.AgentInterface{sdk.NewAgentInterface(card.URL, sdk.TransportProtocolGRPC)},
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
	// The gRPC transport reuses the transport-agnostic request handler, so
	// both bindings serve one Executor adaptation (sdkexec).
	requestHandler := a2asrv.NewHandler(sdkexec.New(exec), a2asrv.WithExtendedAgentCard(wireCard))
	return a2agrpc.NewHandler(requestHandler), nil
}
