// Multi Round-Trip Requests (specification 2026-07-28, SEP-2322): a server
// that needs client-side input (elicitation, sampling, roots) no longer
// sends its own JSON-RPC requests; it answers tools/call, resources/read, or
// prompts/get with an InputRequiredResult and the client retries the
// original request carrying inputResponses (and the opaque requestState).

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
)

// InputRequest is one server→client request embedded in an InputRequiredResult.
type InputRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// InputRequiredError is a result with resultType "input_required": the server
// needs the client to fulfill InputRequests and retry the original request
// (CallToolWithResponses and siblings) echoing RequestState unmodified.
type InputRequiredError struct {
	// InputRequests maps server-assigned ids to the requests to fulfill
	// (elicitation/create, sampling/createMessage, roots/list).
	InputRequests map[string]InputRequest
	// RequestState is opaque server state that must be echoed on retry.
	RequestState string
}

func (e *InputRequiredError) Error() string {
	return fmt.Sprintf("mcp: input required (%d request(s), state %q)",
		len(e.InputRequests), e.RequestState)
}

// checkInputRequired inspects a result envelope: "input_required" produces an
// *InputRequiredError; a missing resultType is "complete" (the specification
// requires treating results from earlier-protocol servers that omit the
// field as complete).
func checkInputRequired(raw json.RawMessage) (*InputRequiredError, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var env struct {
		ResultType    string          `json:"resultType"`
		InputRequests json.RawMessage `json:"inputRequests"`
		RequestState  string          `json:"requestState"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil // not an object envelope: leave it to the method decoder
	}
	if env.ResultType != "input_required" {
		return nil, nil
	}
	e := &InputRequiredError{RequestState: env.RequestState}
	if len(env.InputRequests) > 0 {
		e.InputRequests = map[string]InputRequest{}
		if err := json.Unmarshal(env.InputRequests, &e.InputRequests); err != nil {
			return nil, fmt.Errorf("mcp: decode inputRequests: %w", err)
		}
	}
	return e, nil
}

// CallToolWithResponses retries a tools/call that returned
// *InputRequiredError, supplying the fulfilled inputResponses and the
// requestState from that error (echoed unmodified; a fresh JSON-RPC id is
// issued, as the specification requires).
func (c *Client) CallToolWithResponses(ctx context.Context, name string, args map[string]any, inputResponses map[string]any, requestState string) (string, error) {
	return c.callTool(ctx, Tool{Name: name}, args, inputResponses, requestState)
}

// ReadResourceWithResponses retries a resources/read that returned
// *InputRequiredError. See CallToolWithResponses.
func (c *Client) ReadResourceWithResponses(ctx context.Context, uri string, inputResponses map[string]any, requestState string) (string, error) {
	params := withMRTR(map[string]any{"uri": uri}, inputResponses, requestState)
	raw, err := c.requestOpts(ctx, "resources/read", params, callOpts{name: uri})
	if err != nil {
		return "", err
	}
	return decodeResourceText(raw)
}

// GetPromptWithResponses retries a prompts/get that returned
// *InputRequiredError. See CallToolWithResponses.
func (c *Client) GetPromptWithResponses(ctx context.Context, name string, args map[string]any, inputResponses map[string]any, requestState string) (string, error) {
	params := withMRTR(map[string]any{"name": name, "arguments": args}, inputResponses, requestState)
	return c.getPrompt(ctx, params, name)
}

// withMRTR adds the retry fields to a request's params, omitting them when
// unset (the specification forbids echoing a requestState that the server
// did not send).
func withMRTR(params map[string]any, inputResponses map[string]any, requestState string) map[string]any {
	if inputResponses != nil {
		params["inputResponses"] = inputResponses
	}
	if requestState != "" {
		params["requestState"] = requestState
	}
	return params
}
