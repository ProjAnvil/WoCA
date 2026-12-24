// mcp/streamable.go implements the MCP streamable-HTTP client
// transport: POST JSON-RPC with JSON or SSE responses, session and
// auth headers, and SSRF policy.

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/security"
)

// httpTransport implements transport over the MCP "streamable HTTP" transport:
// JSON-RPC requests are POSTed to an endpoint and the response may be a single
// JSON object or an SSE stream. Against stateless 2026-07-28 servers the
// required request-metadata headers (MCP-Protocol-Version, Mcp-Method,
// Mcp-Name, and any Mcp-Param-* from x-mcp-header tool parameters) are
// mirrored from the JSON-RPC body and no session id is threaded; against
// legacy servers the Mcp-Session-Id header still threads the server-assigned
// session.
type httpTransport struct {
	client   *http.Client
	endpoint string
	// token, when set, supplies a Bearer token for every request (MCP OAuth).
	token func() string
	// headers, when set, are applied to every request (structured MCP
	// specs; the token's Authorization wins on collision).
	headers map[string]string

	// sessionMu guards session, which is updated concurrently by roundTrip.
	sessionMu sync.Mutex
	session   string

	notifier func(method string, params json.RawMessage)
}

func newHTTPTransport(endpoint string) *httpTransport {
	if err := security.ValidateURL(endpoint, mcpSSRFPolicy()); err != nil {
		return nil
	}
	return &httpTransport{
		client:   &http.Client{Timeout: 60 * time.Second},
		endpoint: endpoint,
	}
}

// NewStreamableHTTPAuthHeaders is NewStreamableHTTPAuth with static
// request headers (structured MCP specs).
func NewStreamableHTTPAuthHeaders(name, endpoint string, token func() string, headers map[string]string) *Client {
	t := newHTTPTransport(endpoint)
	if t == nil {
		return nil
	}
	t.token = token
	t.headers = headers
	return newClient(name, t)
}

// NewStreamableHTTPAuth builds an MCP client whose HTTP requests carry a
// Bearer token from the supplier (MCP OAuth; empty tokens are skipped).
func NewStreamableHTTPAuth(name, endpoint string, token func() string) *Client {
	t := newHTTPTransport(endpoint)
	if t == nil {
		return nil
	}
	t.token = token
	return newClient(name, t)
}

// applyAuth sets the Authorization header when a token supplier is wired
// (after any static headers, so the token wins on collision).
func (t *httpTransport) applyAuth(req *http.Request) {
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	if t.token == nil {
		return
	}
	if tok := t.token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
}

// mcpSSRFPolicy allows loopback (a user explicitly configures a local MCP
// server) but still blocks private, link-local, and cloud-metadata targets.
// Loopback is whitelisted via AllowedHosts because the library's
// BlockPrivateIPs check also covers loopback.
func mcpSSRFPolicy() security.SSRFPolicy {
	p := security.DefaultSSRFPolicy()
	p.BlockLocalhost = false
	p.AllowedHosts = map[string]bool{
		"127.0.0.1": true,
		"localhost": true,
		"::1":       true,
	}
	return p
}

// NewStreamableHTTP builds an MCP client over the streamable HTTP transport.
// It returns nil when the endpoint fails SSRF validation (private, link-local,
// or cloud-metadata hosts; loopback is allowed).
func NewStreamableHTTP(name, endpoint string) *Client {
	t := newHTTPTransport(endpoint)
	if t == nil {
		return nil
	}
	return newClient(name, t)
}

func (t *httpTransport) setNotifier(fn func(string, json.RawMessage)) { t.notifier = fn }

// getSession returns the current session id, guarded for concurrent access.
func (t *httpTransport) getSession() string {
	t.sessionMu.Lock()
	defer t.sessionMu.Unlock()
	return t.session
}

// setSession records the server-provided session id, guarded for concurrent access.
func (t *httpTransport) setSession(s string) {
	t.sessionMu.Lock()
	t.session = s
	t.sessionMu.Unlock()
}

func (t *httpTransport) roundTrip(ctx context.Context, id int64, req []byte, opts roundTripOpts) (rpcResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(req))
	if err != nil {
		return rpcResponse{}, err
	}
	t.applyRequestHeaders(httpReq, opts)

	resp, err := t.client.Do(httpReq)
	if err != nil {
		return rpcResponse{}, fmt.Errorf("mcp: streamable http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" && !opts.modern {
		t.setSession(sid)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return rpcResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		// A body that is a JSON-RPC error response is a legitimate in-band
		// rejection (modern servers use 400/404 with JSON-RPC errors): pass
		// it through so era detection can recognize modern error codes.
		var erpc rpcResponse
		if err := json.Unmarshal(body, &erpc); err == nil && erpc.Error != nil {
			erpc.ID = id
			return erpc, nil
		}
		return rpcResponse{}, fmt.Errorf("mcp: streamable http returned %d: %s", resp.StatusCode, body)
	}

	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return parseSSE(body, id, t.notifier)
	}
	var out rpcResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return rpcResponse{}, fmt.Errorf("mcp: decode response: %w", err)
	}
	return out, nil
}

// applyRequestHeaders sets the transport headers for one POST: content
// negotiation, auth, the modern-era request-metadata headers (2026-07-28),
// or the legacy session threading.
func (t *httpTransport) applyRequestHeaders(httpReq *http.Request, opts roundTripOpts) {
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if opts.modern {
		// Stateless 2026-07-28: the protocol version also rides in a header
		// (it must match the body's _meta), the method and target name are
		// mirrored for intermediaries, and sessions do not exist.
		httpReq.Header.Set("MCP-Protocol-Version", opts.version)
		if opts.method != "" {
			httpReq.Header.Set("Mcp-Method", opts.method)
		}
		if opts.name != "" {
			httpReq.Header.Set("Mcp-Name", encodeHeaderValue(opts.name))
		}
		for k, v := range opts.headers {
			httpReq.Header.Set(k, v)
		}
		return
	}
	if sid := t.getSession(); sid != "" {
		httpReq.Header.Set("Mcp-Session-Id", sid)
	}
}

func (t *httpTransport) send(req []byte) error {
	httpReq, err := http.NewRequest(http.MethodPost, t.endpoint, bytes.NewReader(req))
	if err != nil {
		return err
	}
	t.applyRequestHeaders(httpReq, roundTripOpts{})
	t.applyAuth(httpReq)
	resp, err := t.client.Do(httpReq)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (t *httpTransport) close() error { return nil }

// listen opens the server's notification stream and dispatches server
// notifications through the notifier until ctx is done or the stream ends.
// A non-nil reqBody (modern era, 2026-07-28) is a serialized
// subscriptions/listen request POSTed to the endpoint whose SSE response
// carries the opted-in change notifications; a nil reqBody (legacy era)
// opens the long-lived GET SSE connection the older revisions defined.
func (t *httpTransport) listen(ctx context.Context, reqBody []byte, opts roundTripOpts) error {
	var body io.Reader
	method := http.MethodGet
	if reqBody != nil {
		method = http.MethodPost
		body = bytes.NewReader(reqBody)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, t.endpoint, body)
	if err != nil {
		return err
	}
	httpReq.Header.Set("Accept", "text/event-stream")
	if reqBody != nil {
		t.applyRequestHeaders(httpReq, opts)
	} else if sid := t.getSession(); sid != "" {
		httpReq.Header.Set("Mcp-Session-Id", sid)
	}
	t.applyAuth(httpReq)
	// The listen connection is intentionally long-lived, so use a client
	// without a timeout; its lifetime is governed by ctx.
	c := *t.client
	c.Timeout = 0
	resp, err := c.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("mcp: streamable http listen: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		rest, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data := strings.TrimSpace(rest)
		if data == "" || data == "[DONE]" {
			continue
		}
		var raw struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(data), &raw); err != nil {
			continue
		}
		if raw.Method != "" && raw.ID == nil {
			if t.notifier != nil {
				t.notifier(raw.Method, raw.Params)
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("mcp: streamable http listen: %w", err)
	}
	return nil
}

// parseSSE extracts the JSON-RPC response matching id from an SSE body,
// dispatching notifications through notifier.
func parseSSE(body []byte, id int64, notifier func(string, json.RawMessage)) (rpcResponse, error) {
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data := strings.TrimSpace(rest)
		if data == "" || data == "[DONE]" {
			continue
		}
		var raw struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *rpcError       `json:"error"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(data), &raw); err != nil {
			continue
		}
		if raw.Method != "" && raw.ID == nil {
			if notifier != nil {
				notifier(raw.Method, raw.Params)
			}
			continue
		}
		if raw.ID != nil && *raw.ID == id {
			return rpcResponse{ID: id, Result: raw.Result, Error: raw.Error}, nil
		}
	}
	return rpcResponse{}, fmt.Errorf("mcp: no response for id %d in SSE stream", id)
}
