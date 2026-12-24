// client.go is the a2a wire client: Dial resolves a remote spec to a
// RemoteAgent over JSON-RPC (card fetch, HTTP transport, endpoint
// override) and delegates via blocking Send, streaming Stream, and Cancel.

package a2a

import (
	"context"
	"fmt"
	"iter"
	"net/http"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/partners/net/internal/sdkexec"
)

// RemoteAgent is a connected peer on the wire side: the client counterpart
// of NewJSONRPCServer. Hosts resolve delegate targets to a RemoteAgent when
// the peer is not served by a local executor.
type RemoteAgent struct {
	client *a2aclient.Client
	card   enginea2a.AgentCard
}

// dialConfig carries the Dial options.
type dialConfig struct {
	client   *http.Client
	endpoint string
}

// DialOption customizes Dial.
type DialOption func(*dialConfig)

// WithHTTPClient supplies the HTTP client used for both the card fetch and
// the JSON-RPC transport. Intermediary frontings (a relay fronting several
// peers) inject their routing/credentials by wrapping the client's
// RoundTripper — the SDK transport honors the client verbatim.
func WithHTTPClient(c *http.Client) DialOption {
	return func(dc *dialConfig) { dc.client = c }
}

// WithEndpointOverride rewrites the card's advertised endpoint to the
// given URL after the card fetch. Fronting topologies need it: a peer
// reached through a relay advertises its LOCAL address in the card, which
// the caller cannot dial — the reachable endpoint is the fronting, and
// the transport (WithHTTPClient's RoundTripper) carries the routing.
func WithEndpointOverride(url string) DialOption {
	return func(dc *dialConfig) { dc.endpoint = url }
}

// Dial fetches the agent card below spec.CardURL and connects a JSON-RPC
// client. spec.Peer rides as X-Woca-Peer on the card fetch; for the
// transport it must travel through WithHTTPClient's RoundTripper (the SDK
// owns the request headers past the card fetch). For the gRPC binding use
// the sibling grpc package's dialer.
func Dial(ctx context.Context, spec enginea2a.A2ARemoteSpec, opts ...DialOption) (*RemoteAgent, error) {
	var dc dialConfig
	for _, opt := range opts {
		opt(&dc)
	}
	if spec.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.ConnectTimeout)
		defer cancel()
	}
	card, err := sdkexec.FetchCard(ctx, spec, dc.client)
	if err != nil {
		if spec.Optional {
			return nil, fmt.Errorf("a2a: optional remote %q unreachable: %w", spec.Name, err)
		}
		return nil, fmt.Errorf("a2a: dial %q: %w", spec.Name, err)
	}
	factoryOpts := []a2aclient.FactoryOption{}
	if dc.client != nil {
		factoryOpts = append(factoryOpts, a2aclient.WithJSONRPCTransport(dc.client))
	}
	if dc.endpoint != "" {
		// The fronting shape: discovery rode the relay (the fetch above,
		// X-Woca-Peer and all); execution targets the fronting too.
		for _, iface := range card.SupportedInterfaces {
			iface.URL = dc.endpoint
		}
	}
	client, err := a2aclient.NewFromCard(ctx, card, factoryOpts...)
	if err != nil {
		return nil, fmt.Errorf("a2a: client for %q: %w", spec.Name, err)
	}
	return &RemoteAgent{client: client, card: sdkexec.CardFromSDK(card)}, nil
}

// Card returns the peer's discovery card in the process vocabulary.
func (r *RemoteAgent) Card() enginea2a.AgentCard { return r.card }

// Close releases the underlying transport.
func (r *RemoteAgent) Close() error { return r.client.Destroy() }

// Send performs a blocking delegation: it blocks until the peer reports a
// terminal state (or input-required, which the caller answers by sending
// again with the returned task id as context).
func (r *RemoteAgent) Send(ctx context.Context, contextID, message, caller string) (enginea2a.Task, error) {
	res, err := r.client.SendMessage(ctx, sendRequest(contextID, message, caller))
	if err != nil {
		return enginea2a.Task{}, fmt.Errorf("a2a: send: %w", err)
	}
	return taskFromResult(res)
}

// Stream performs a streaming delegation, yielding task events until a
// terminal snapshot.
func (r *RemoteAgent) Stream(ctx context.Context, contextID, message, caller string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		for ev, err := range r.client.SendStreamingMessage(ctx, sendRequest(contextID, message, caller)) {
			if err != nil {
				yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: stream: %w", err))
				return
			}
			te, ok := sdkexec.EventFromSDK(ev)
			if !ok {
				continue
			}
			if !yield(te, nil) {
				return
			}
		}
	}
}

// Cancel asks the peer to stop a task.
func (r *RemoteAgent) Cancel(ctx context.Context, taskID string) error {
	_, err := r.client.CancelTask(ctx, &sdk.CancelTaskRequest{ID: sdk.TaskID(taskID)})
	if err != nil {
		return fmt.Errorf("a2a: cancel: %w", err)
	}
	return nil
}

func sendRequest(contextID, message, caller string) *sdk.SendMessageRequest {
	msg := sdk.NewMessage(sdk.MessageRoleUser, sdk.NewTextPart(message))
	if contextID != "" {
		msg.ContextID = contextID
	}
	req := &sdk.SendMessageRequest{Message: msg}
	if caller != "" {
		// Request-level metadata: the SDK surfaces it on
		// ExecutorContext.Metadata (message-level metadata does not travel
		// there — pinned by TestCallerMetadataArrives).
		req.Metadata = map[string]any{"caller": caller}
	}
	return req
}

// taskFromResult converts a SendMessageResult (Message or Task) to the
// process vocabulary. A bare reply Message completes a synthetic task.
func taskFromResult(res sdk.SendMessageResult) (enginea2a.Task, error) {
	switch v := res.(type) {
	case *sdk.Task:
		return sdkexec.TaskFromSDK(v), nil
	case *sdk.Message:
		var text string
		for _, p := range v.Parts {
			if t, ok := p.Content.(sdk.Text); ok {
				if text != "" {
					text += "\n"
				}
				text += string(t)
			}
		}
		return enginea2a.Task{
			ID:            string(v.ID),
			ContextID:     v.ContextID,
			State:         enginea2a.TaskCompleted,
			StatusMessage: text,
		}, nil
	}
	return enginea2a.Task{}, fmt.Errorf("a2a: unexpected send result %T", res)
}
