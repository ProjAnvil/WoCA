// Package mcp implements a minimal Model Context Protocol client over the
// stdio and streamable-HTTP transports: tools/list, tools/call,
// resources/list, resources/read, prompts, and server→client notifications
// over JSON-RPC.
//
// The client is dual-era (specification 2026-07-28, "Versioning"):
// against servers that speak the stateless 2026-07-28 revision it sends no
// handshake and carries the protocol version, client identity, and
// capabilities in each request's `_meta`; against older servers it falls
// back to the 2024-11-05 initialize handshake. The era is detected once, in
// Initialize, by probing server/discover.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/projanvil/woca/engine/platform/executor"
)

// protocolVersion is the current stateless revision this client speaks
// (specification 2026-07-28).
const protocolVersion = "2026-07-28"

// legacyProtocolVersion is the newest initialize-handshake revision the
// fallback path implements.
const legacyProtocolVersion = "2024-11-05"

// The _meta keys of the stateless 2026-07-28 revision.
const (
	metaProtocolVersion = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo      = "io.modelcontextprotocol/clientInfo"
	metaClientCaps      = "io.modelcontextprotocol/clientCapabilities"
)

// clientInfoVersion is the client version reported per request and in the
// legacy initialize handshake.
const clientInfoVersion = "0.1.0"

// The JSON-RPC error codes that identify a server speaking a modern
// (2026-07-28) revision: era detection must fall back only on errors that
// are NOT one of these (specification "Versioning: Backward Compatibility").
// -32004 is the earlier-draft numbering of UnsupportedProtocolVersion.
const (
	errHeaderMismatch            = -32020
	errMissingClientCapability   = -32021
	errUnsupportedProtocolNew    = -32022
	errUnsupportedProtocolLegacy = -32004
)

func isModernErrorCode(code int) bool {
	return code == errHeaderMismatch || code == errMissingClientCapability ||
		code == errUnsupportedProtocolNew || code == errUnsupportedProtocolLegacy
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("mcp: error %d: %s", e.Code, e.Message) }

// UnsupportedProtocolVersionError is the modern version-negotiation error
// (JSON-RPC -32022): the server does not implement the requested protocol
// version and lists the ones it does.
type UnsupportedProtocolVersionError struct {
	Requested string
	Supported []string
}

func (e *UnsupportedProtocolVersionError) Error() string {
	return fmt.Sprintf("mcp: unsupported protocol version %q (server supports %v)",
		e.Requested, e.Supported)
}

// clientEra is which protocol revision a connection speaks; it is decided
// once by Initialize and then fixed for the client's lifetime.
type clientEra uint8

const (
	eraUnset  clientEra = iota
	eraModern           // stateless 2026-07-28: per-request _meta, no handshake
	eraLegacy           // 2024-11-05: initialize handshake
)

// legacyFixed marks transports pinned to the legacy revision by explicit
// configuration (the sse+ binding): there is no modern era to probe.
type legacyFixed interface {
	fixedLegacy() bool
}

// Client is an MCP client over a transport.
type Client struct {
	name string
	t    transport

	// era and version are set by Initialize and read by every request.
	// Initialize must complete before requests are issued concurrently.
	era     clientEra
	version string

	// OnNotification, when set, receives server→client notifications (JSON-RPC
	// messages with a method but no id).
	OnNotification func(method string, params json.RawMessage)

	// mu guards nextID only. The round-trip itself is not serialized so that
	// transports may run concurrent requests.
	mu     sync.Mutex
	nextID int64

	// toolsMu guards toolHeaders, the x-mcp-header annotations from the most
	// recent tools/list, keyed by tool name. CallTool has no schema of its
	// own; the cache lets direct calls mirror annotated parameters too.
	toolsMu     sync.RWMutex
	toolHeaders map[string][]paramHeader
}

func newClient(name string, t transport) *Client {
	c := &Client{name: name, t: t}
	t.setNotifier(func(method string, params json.RawMessage) {
		if c.OnNotification != nil {
			c.OnNotification(method, params)
		}
	})
	return c
}

// NewClient builds a stdio client over an arbitrary writer/reader pair
// (testable).
func NewClient(name string, w io.Writer, r io.Reader, closer func() error) *Client {
	t := newStdioTransportFromIO(w, r)
	t.closer = closer
	return newClient(name, t)
}

// NewStdio builds a stdio client that spawns a process on the local machine.
func NewStdio(name, command string, args ...string) *Client {
	return NewStdioWithExecutor(nil, name, command, args...)
}

// NewStdioWithExecutor is NewStdio with an explicit execution backend for the
// server process; a nil executor falls back to the local machine.
func NewStdioWithExecutor(x executor.Executor, name, command string, args ...string) *Client {
	if x == nil {
		x = executor.NewLocal()
	}
	t := newStdioTransport(x, name, command, args...)
	if t == nil {
		return nil
	}
	return newClient(name, t)
}

// Initialize negotiates the protocol era and completes any handshake. It
// probes server/discover with modern per-request metadata: a DiscoverResult
// or a recognized modern error selects the stateless 2026-07-28 revision,
// anything else falls back to the 2024-11-05 initialize handshake (the
// specification's dual-era client). Transports pinned to the legacy revision
// (sse+) skip the probe.
func (c *Client) Initialize(ctx context.Context) error {
	if _, fixed := c.t.(legacyFixed); fixed {
		c.era, c.version = eraLegacy, legacyProtocolVersion
		return c.legacyInitialize(ctx)
	}
	// Probe optimistically as a modern client; the fallback paths below
	// rewrite the era.
	c.era, c.version = eraModern, protocolVersion
	raw, err := c.request(ctx, "server/discover", map[string]any{})
	var upv *UnsupportedProtocolVersionError
	if errors.As(err, &upv) {
		if !slices.Contains(upv.Supported, protocolVersion) {
			// No mutually supported modern version. A dual-era server still
			// answers initialize; a modern-only server rejects it, which is
			// the actionable error to surface.
			if lerr := c.fallBackLegacy(ctx); lerr != nil {
				return fmt.Errorf("mcp: no mutually supported version, %w; legacy handshake: %w", upv, lerr)
			}
			return nil
		}
		// The server listed our version after all: retry the probe once with
		// the same version (the first response may have raced a deployment).
		raw, err = c.request(ctx, "server/discover", map[string]any{})
	}
	if err != nil {
		var rerr *rpcError
		if errors.As(err, &rerr) && isModernErrorCode(rerr.Code) {
			// A modern server rejected the request itself (headers,
			// capabilities): surface it rather than masking it with a
			// legacy fallback.
			return err
		}
		// Not a modern error: a legacy server (or transport-level failure).
		// Fall back to the initialize handshake, keeping its error.
		return c.fallBackLegacy(ctx)
	}
	var d struct {
		SupportedVersions []string `json:"supportedVersions"`
	}
	if err := json.Unmarshal(raw, &d); err == nil && slices.Contains(d.SupportedVersions, protocolVersion) {
		return nil // stateless 2026-07-28: no handshake to complete
	}
	// The server answered discover without our version (or with a result a
	// legacy server produced for an unknown method): legacy handshake.
	return c.fallBackLegacy(ctx)
}

// fallBackLegacy switches the connection to the 2024-11-05 initialize
// handshake.
func (c *Client) fallBackLegacy(ctx context.Context) error {
	c.era, c.version = eraLegacy, legacyProtocolVersion
	return c.legacyInitialize(ctx)
}

// legacyInitialize performs the 2024-11-05 handshake: initialize followed by
// the notifications/initialized notification.
func (c *Client) legacyInitialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": legacyProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": c.name, "version": clientInfoVersion},
	}
	if _, err := c.request(ctx, "initialize", params); err != nil {
		return err
	}
	note := rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"}
	return c.notify(note)
}

// Era reports the negotiated protocol revision: "2026-07-28" (stateless) or
// "2024-11-05" (legacy handshake); empty before Initialize.
func (c *Client) Era() string {
	switch c.era {
	case eraModern:
		return c.version
	case eraLegacy:
		return legacyProtocolVersion
	}
	return ""
}

// Tool is a tool exposed by an MCP server.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`

	// paramHeaders are the x-mcp-header annotations extracted from
	// InputSchema; the HTTP transport mirrors the annotated argument values
	// into Mcp-Param-* headers (specification 2026-07-28, SEP-2243).
	paramHeaders []paramHeader
}

// Name returns the server name this client was configured with.
func (c *Client) Name() string { return c.name }

// ListTools fetches the server's tool list. Over the HTTP transport, tools
// whose inputSchema carries an invalid x-mcp-header annotation are excluded
// (the specification requires rejecting them); stdio and legacy SSE servers
// keep them, where the annotations are ignorable.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	raw, err := c.request(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("mcp: decode tools/list: %w", err)
	}
	_, isHTTP := c.t.(*httpTransport)
	tools := out.Tools[:0:0]
	headers := make(map[string][]paramHeader, len(out.Tools))
	for _, t := range out.Tools {
		specs, ok := validateParamHeaders(t.InputSchema)
		if !ok && isHTTP {
			continue
		}
		headers[t.Name] = specs
		t.paramHeaders = specs
		tools = append(tools, t)
	}
	c.toolsMu.Lock()
	c.toolHeaders = headers
	c.toolsMu.Unlock()
	return tools, nil
}

// CallTool calls a tool and returns the concatenated text content.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	return c.callTool(ctx, Tool{Name: name}, args, nil, "")
}

// callTool is CallTool plus the MRTR retry fields and the tool's schema
// (for x-mcp-header argument mirroring).
func (c *Client) callTool(ctx context.Context, t Tool, args map[string]any, inputResponses map[string]any, requestState string) (string, error) {
	specs := t.paramHeaders
	if specs == nil {
		c.toolsMu.RLock()
		specs = c.toolHeaders[t.Name]
		c.toolsMu.RUnlock()
	}
	params := withMRTR(map[string]any{"name": t.Name, "arguments": args}, inputResponses, requestState)
	opts := callOpts{name: t.Name, headers: paramHeaderValues(specs, args)}
	raw, err := c.requestOpts(ctx, "tools/call", params, opts)
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("mcp: decode tools/call: %w", err)
	}
	if out.IsError {
		return "", fmt.Errorf("mcp: tool %s returned an error", t.Name)
	}
	var result strings.Builder
	for _, block := range out.Content {
		if block.Type == "text" {
			result.WriteString(block.Text)
		}
	}
	return result.String(), nil
}

// Close releases the underlying transport.
func (c *Client) Close() error {
	if c.t == nil {
		return nil
	}
	return c.t.close()
}

// Listen opens the server's notification stream and dispatches server
// notifications through OnNotification until ctx is done: in the modern era
// a subscriptions/listen POST (opting in to the list-changed types); in the
// legacy era a long-lived GET SSE connection (streamable HTTP transport
// only). For the stdio transport it is a no-op returning nil (notifications
// already arrive inline on stdin).
func (c *Client) Listen(ctx context.Context) error {
	l, ok := c.t.(interface {
		listen(context.Context, []byte, roundTripOpts) error
	})
	if !ok {
		return nil
	}
	if c.era != eraModern {
		return l.listen(ctx, nil, roundTripOpts{})
	}
	params := c.injectMeta(ctx, map[string]any{
		"notifications": map[string]any{
			"toolsListChanged":     true,
			"promptsListChanged":   true,
			"resourcesListChanged": true,
		},
	})
	req := rpcRequest{JSONRPC: "2.0", ID: c.allocateID(), Method: "subscriptions/listen", Params: params}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return l.listen(ctx, data, roundTripOpts{modern: true, version: c.version, method: "subscriptions/listen"})
}

func (c *Client) allocateID() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

func (c *Client) notify(req rpcRequest) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return c.t.send(data)
}

// callOpts carries per-request hints that do not belong to the JSON-RPC
// params themselves.
type callOpts struct {
	name    string            // Mcp-Name source: params.name or params.uri
	headers map[string]string // Mcp-Param-* headers (already encoded)
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return c.requestOpts(ctx, method, params, callOpts{})
}

func (c *Client) requestOpts(ctx context.Context, method string, params any, opts callOpts) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := c.allocateID()

	req := rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: c.injectMeta(ctx, params)}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ropts := roundTripOpts{
		modern:  c.era == eraModern,
		version: c.version,
		method:  method,
		name:    opts.name,
		headers: opts.headers,
	}
	resp, err := c.t.roundTrip(ctx, id, data, ropts)
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		var rerr *rpcError = resp.Error
		if c.era == eraModern && (rerr.Code == errUnsupportedProtocolNew || rerr.Code == errUnsupportedProtocolLegacy) {
			return nil, parseUnsupportedProtocolVersion(rerr)
		}
		return nil, rerr
	}
	if inputRequired, err := checkInputRequired(resp.Result); err != nil {
		return nil, err
	} else if inputRequired != nil {
		return nil, inputRequired
	}
	return resp.Result, nil
}

// parseUnsupportedProtocolVersion decodes the error's data payload
// ({"supported": [...], "requested": "..."}).
func parseUnsupportedProtocolVersion(rerr *rpcError) *UnsupportedProtocolVersionError {
	upv := &UnsupportedProtocolVersionError{Requested: protocolVersion}
	if len(rerr.Data) > 0 {
		var d struct {
			Supported []string `json:"supported"`
			Requested string   `json:"requested"`
		}
		if err := json.Unmarshal(rerr.Data, &d); err == nil {
			upv.Supported, upv.Requested = d.Supported, d.Requested
		}
	}
	if upv.Requested == "" {
		upv.Requested = protocolVersion
	}
	return upv
}

// injectMeta merges the stateless revision's required _meta fields (protocol
// version, client identity, capabilities) plus the W3C trace-context keys
// (traceparent/tracestate/baggage, SEP-414) into the request params. It is a
// no-op outside the modern era.
func (c *Client) injectMeta(ctx context.Context, params any) any {
	if c.era != eraModern || params == nil {
		return params
	}
	m, ok := params.(map[string]any)
	if !ok {
		b, err := json.Marshal(params)
		if err != nil {
			return params
		}
		m = map[string]any{}
		if json.Unmarshal(b, &m) != nil {
			return params
		}
	}
	meta, _ := m["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		m["_meta"] = meta
	}
	meta[metaProtocolVersion] = c.version
	meta[metaClientInfo] = map[string]any{"name": c.name, "version": clientInfoVersion}
	meta[metaClientCaps] = map[string]any{}
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	for k, v := range carrier {
		meta[k] = v
	}
	return m
}

// Resource is a resource exposed by an MCP server.
type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// ListResources fetches the server's resources.
func (c *Client) ListResources(ctx context.Context) ([]Resource, error) {
	raw, err := c.request(ctx, "resources/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Resources []Resource `json:"resources"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("mcp: decode resources/list: %w", err)
	}
	return out.Resources, nil
}

// ReadResource reads a resource by URI, returning its text content.
func (c *Client) ReadResource(ctx context.Context, uri string) (string, error) {
	raw, err := c.requestOpts(ctx, "resources/read", map[string]any{"uri": uri}, callOpts{name: uri})
	if err != nil {
		return "", err
	}
	return decodeResourceText(raw)
}

func decodeResourceText(raw json.RawMessage) (string, error) {
	var out struct {
		Contents []struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("mcp: decode resources/read: %w", err)
	}
	var b []string
	for _, c := range out.Contents {
		b = append(b, c.Text)
	}
	return strings.Join(b, "\n"), nil
}
