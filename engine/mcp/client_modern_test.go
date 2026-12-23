// Stateless-era (specification 2026-07-28) client behavior: the
// server/discover era probe, per-request _meta, resultType handling, MRTR
// retries, and OTel trace-context propagation.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// modernRequestLog records one received JSON-RPC request.
type modernRequestLog struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// startModernServer runs an in-process stdio JSON-RPC server whose handler
// can reply per attempt; it records every request for assertions.
// Notifications (no id) are read and dropped without a response — the pipe
// write of a response nobody reads would deadlock the server goroutine.
func startModernServer(t *testing.T, respond func(nth int, req modernRequestLog) (any, error)) (*Client, *[]modernRequestLog) {
	t.Helper()
	var log []modernRequestLog
	serverR, clientW := io.Pipe()
	clientR, serverW := io.Pipe()
	go func() {
		defer serverR.Close()
		defer serverW.Close()
		sc := bufio.NewScanner(serverR)
		for sc.Scan() {
			var req modernRequestLog
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil || req.Method == "" || req.ID == nil {
				continue // garbage or one-way notification
			}
			log = append(log, req)
			result, err := respond(len(log), req)
			resp := rpcResponse{JSONRPC: "2.0", ID: *req.ID}
			if err != nil {
				var rerr *rpcError
				if errors.As(err, &rerr) {
					resp.Error = rerr
				} else {
					resp.Error = &rpcError{Code: -32600, Message: err.Error()}
				}
			} else {
				raw, _ := json.Marshal(result)
				resp.Result = raw
			}
			data, _ := json.Marshal(resp)
			_, _ = serverW.Write(append(data, '\n'))
		}
	}()
	t.Cleanup(func() { _ = clientW.Close(); _ = serverW.Close() })
	return NewClient("woca", clientW, clientR, nil), &log
}

func discoverResult(versions ...string) map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": versions,
	}
}

// TestModernStdioStateless: Given a server that answers server/discover
// with a DiscoverResult naming 2026-07-28, When the client initializes,
// lists tools, and calls one, Then it is spoken to statelessly — no
// initialize handshake — and every request carries the required _meta
// (protocolVersion, clientInfo, clientCapabilities).
func TestModernStdioStateless(t *testing.T) {
	client, log := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return discoverResult("2025-06-18", "2026-07-28"), nil
		case "tools/list":
			return map[string]any{"resultType": "complete", "tools": []map[string]any{
				{"name": "echo", "description": "d", "inputSchema": map[string]any{"type": "object"}},
			}}, nil
		case "tools/call":
			return map[string]any{"resultType": "complete", "content": []map[string]any{{"type": "text", "text": "ok"}}}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})

	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if era := client.Era(); era != "2026-07-28" {
		t.Fatalf("Era = %q, want 2026-07-28", era)
	}
	tools, err := client.ListTools(t.Context())
	if err != nil || len(tools) != 1 {
		t.Fatalf("ListTools = %+v err=%v", tools, err)
	}
	out, err := client.CallTool(t.Context(), "echo", map[string]any{"m": "x"})
	if err != nil || out != "ok" {
		t.Fatalf("CallTool = %q err=%v", out, err)
	}

	for _, req := range *log {
		if req.Method == "initialize" || req.Method == "notifications/initialized" {
			t.Fatalf("stateless era must not handshake, saw %s", req.Method)
		}
		if req.Method == "notifications/initialized" {
			continue
		}
		var p struct {
			Meta map[string]any `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			t.Fatalf("%s params: %v", req.Method, err)
		}
		if p.Meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" {
			t.Fatalf("%s _meta.protocolVersion = %v", req.Method, p.Meta["io.modelcontextprotocol/protocolVersion"])
		}
		ci, _ := p.Meta["io.modelcontextprotocol/clientInfo"].(map[string]any)
		if ci == nil || ci["name"] != "woca" {
			t.Fatalf("%s _meta.clientInfo = %v", req.Method, p.Meta["io.modelcontextprotocol/clientInfo"])
		}
		if _, ok := p.Meta["io.modelcontextprotocol/clientCapabilities"]; !ok {
			t.Fatalf("%s _meta lacks clientCapabilities", req.Method)
		}
	}
}

// TestModernProbeMethodNotFoundFallsBack: Given a legacy server that
// rejects the probe with method-not-found, When Initialize runs, Then the
// client falls back to the 2024-11-05 handshake — discover then initialize
// on the wire, with the protocolVersion field and no modern _meta in the
// initialize params.
func TestModernProbeMethodNotFoundFallsBack(t *testing.T) {
	client, log := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return nil, &rpcError{Code: -32601, Message: "method not found"}
		case "initialize":
			return map[string]any{"protocolVersion": "2024-11-05"}, nil
		case "tools/list":
			return map[string]any{"tools": []map[string]any{{"name": "t"}}}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.Era() != "2024-11-05" {
		t.Fatalf("Era = %q", client.Era())
	}
	if _, err := client.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	methods := make([]string, 0, len(*log))
	for _, r := range *log {
		methods = append(methods, r.Method)
	}
	if !slices.Contains(methods, "initialize") || !slices.Contains(methods, "server/discover") {
		t.Fatalf("request sequence = %v, want discover then initialize", methods)
	}
	// The legacy era must not carry modern _meta: initialize params carry
	// the protocolVersion field instead.
	var initParams map[string]any
	for _, r := range *log {
		if r.Method == "initialize" {
			_ = json.Unmarshal(r.Params, &initParams)
		}
	}
	if v, _ := initParams["protocolVersion"].(string); v != "2024-11-05" {
		t.Fatalf("initialize protocolVersion = %v", initParams["protocolVersion"])
	}
	if _, ok := initParams["_meta"]; ok {
		t.Fatal("legacy initialize must not carry modern _meta")
	}
}

// TestDiscoverResultWithoutModernVersionFallsBack: Given a probe answer
// that does not list 2026-07-28 (including the shape legacy servers
// produce for unknown methods), When Initialize runs, Then the legacy
// handshake is selected.
func TestDiscoverResultWithoutModernVersionFallsBack(t *testing.T) {
	client, _ := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return map[string]any{"tools": []any{}}, nil // legacy unknown-method shape
		case "initialize":
			return map[string]any{"protocolVersion": "2025-06-18"}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.Era() != "2024-11-05" {
		t.Fatalf("Era = %q, want legacy fallback", client.Era())
	}
}

// TestUnsupportedProtocolVersionRetriesProbe: Given a probe whose -32022
// lists our version, When Initialize runs, Then the client retries the
// probe once (two discover attempts) and stays modern.
func TestUnsupportedProtocolVersionRetriesProbe(t *testing.T) {
	client, log := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			if nth == 1 {
				return nil, &rpcError{
					Code:    errUnsupportedProtocolNew,
					Message: "Unsupported protocol version",
					Data:    json.RawMessage(`{"supported":["2026-07-28"],"requested":"1999-01-01"}`),
				}
			}
			return discoverResult("2026-07-28"), nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.Era() != "2026-07-28" {
		t.Fatalf("Era = %q, want modern", client.Era())
	}
	var discovers int
	for _, r := range *log {
		if r.Method == "server/discover" {
			discovers++
		}
	}
	if discovers != 2 {
		t.Fatalf("discover attempts = %d, want 2", discovers)
	}
}

// TestUnsupportedProtocolVersionSurfaces: Given a server that lists no
// mutually supported version and whose legacy handshake also fails,
// When Initialize runs, Then the error is an UnsupportedProtocolVersionError
// naming the supported versions.
func TestUnsupportedProtocolVersionSurfaces(t *testing.T) {
	client, _ := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		if req.Method == "server/discover" {
			return nil, &rpcError{
				Code:    errUnsupportedProtocolNew,
				Message: "Unsupported protocol version",
				Data:    json.RawMessage(`{"supported":["2027-03-26"]}`),
			}
		}
		return nil, &rpcError{Code: -32601, Message: "initialize is removed"}
	})
	err := client.Initialize(t.Context())
	if err == nil {
		t.Fatal("expected failure")
	}
	var upv *UnsupportedProtocolVersionError
	if !errors.As(err, &upv) || !slices.Equal(upv.Supported, []string{"2027-03-26"}) {
		t.Fatalf("err = %v, want UnsupportedProtocolVersionError with supported versions", err)
	}
}

// TestResultTypeMissingIsComplete: Given a result from an earlier-protocol
// server that omits resultType, When CallTool runs, Then it is treated as
// complete and the text comes back.
func TestResultTypeMissingIsComplete(t *testing.T) {
	client, _ := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return discoverResult("2026-07-28"), nil
		case "tools/call":
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "plain"}}}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err := client.CallTool(t.Context(), "t", nil)
	if err != nil || out != "plain" {
		t.Fatalf("CallTool = %q err=%v", out, err)
	}
}

// TestInputRequiredMRTR: Given an input_required result, When CallTool
// runs, Then it surfaces as a typed error carrying the requests and
// state; given the retry through CallToolWithResponses, Then it echoes
// inputResponses and requestState under a fresh JSON-RPC id (the initial
// call carried no requestState).
func TestInputRequiredMRTR(t *testing.T) {
	client, log := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return discoverResult("2026-07-28"), nil
		case "tools/call":
			if nth == 2 { // discover consumed the first slot
				return map[string]any{
					"resultType": "input_required",
					"inputRequests": map[string]any{
						"login": map[string]any{
							"method": "elicitation/create",
							"params": map[string]any{"message": "GitHub username?"},
						},
					},
					"requestState": "opaque-blob",
				}, nil
			}
			return map[string]any{"resultType": "complete", "content": []map[string]any{{"type": "text", "text": "done"}}}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err := client.CallTool(t.Context(), "act", map[string]any{"q": 1})
	var ire *InputRequiredError
	if !errors.As(err, &ire) {
		t.Fatalf("err = %v, want InputRequiredError", err)
	}
	if ire.RequestState != "opaque-blob" || len(ire.InputRequests) != 1 ||
		ire.InputRequests["login"].Method != "elicitation/create" {
		t.Fatalf("InputRequiredError = %+v", ire)
	}

	out, err := client.CallToolWithResponses(t.Context(), "act", map[string]any{"q": 1},
		map[string]any{"login": map[string]any{"action": "accept"}}, ire.RequestState)
	if err != nil || out != "done" {
		t.Fatalf("retry = %q err=%v", out, err)
	}

	var calls []modernRequestLog
	for _, r := range *log {
		if r.Method == "tools/call" {
			calls = append(calls, r)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("tools/call count = %d", len(calls))
	}
	if calls[0].ID == nil || calls[1].ID == nil || *calls[0].ID == *calls[1].ID {
		t.Fatalf("retry must use a fresh id, got %v then %v", calls[0].ID, calls[1].ID)
	}
	var retry map[string]any
	_ = json.Unmarshal(calls[1].Params, &retry)
	if _, ok := retry["inputResponses"]; !ok {
		t.Fatal("retry lacks inputResponses")
	}
	if retry["requestState"] != "opaque-blob" {
		t.Fatalf("retry requestState = %v", retry["requestState"])
	}
	var first map[string]any
	_ = json.Unmarshal(calls[0].Params, &first)
	if _, ok := first["requestState"]; ok {
		t.Fatal("initial call must not carry requestState")
	}
}

// fixedPropagator is a W3C-shaped test propagator: it injects fixed
// traceparent/baggage values, proving the client's SEP-414 propagation
// without pulling the OTel SDK.
type fixedPropagator struct{}

func (fixedPropagator) Inject(_ context.Context, c propagation.TextMapCarrier) {
	c.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	c.Set("baggage", "campaign=external-mcp")
}
func (fixedPropagator) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	return ctx
}
func (fixedPropagator) Fields() []string { return []string{"traceparent", "baggage"} }

// TestOTelMetaPropagation: Given the fixed test propagator installed as
// the active OTel propagator, When requests go out, Then its
// trace-context keys (traceparent, baggage) ride along in the request
// _meta (SEP-414).
func TestOTelMetaPropagation(t *testing.T) {
	otel.SetTextMapPropagator(fixedPropagator{})
	t.Cleanup(func() { otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator()) })

	client, log := startModernServer(t, func(nth int, req modernRequestLog) (any, error) {
		switch req.Method {
		case "server/discover":
			return discoverResult("2026-07-28"), nil
		case "tools/list":
			return map[string]any{"tools": []any{}}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "unknown"}
	})
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, r := range *log {
		var p struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		if err := json.Unmarshal(r.Params, &p); err != nil {
			t.Fatal(err)
		}
		if string(p.Meta["traceparent"]) != `"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"` {
			t.Fatalf("%s _meta.traceparent = %s", r.Method, p.Meta["traceparent"])
		}
		if string(p.Meta["baggage"]) != `"campaign=external-mcp"` {
			t.Fatalf("%s _meta.baggage = %s", r.Method, p.Meta["baggage"])
		}
	}
}
