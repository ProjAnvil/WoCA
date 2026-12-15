// The MCP "HTTP with SSE" transport (protocol 2024-11-05; deprecated in
// 2025-03-26 and classified Deprecated under the 2026-07-28 feature
// lifecycle policy): one long-lived GET event stream carries
// an initial `endpoint` event naming the URI to POST messages to, and every
// server→client message as `message` events. Client→server messages are
// plain JSON POSTs that the server acknowledges (202) without a body —
// responses arrive on the stream. Deployed fleets still speak only this
// transport, so the client keeps it; the transport choice is explicit
// (no POST-then-GET sniffing on the streamable URL). Connections over this
// transport are pinned to the legacy revision: there is no modern era to
// probe.

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/projanvil/langchain-golang/core/security"
)

// sseEndpointWait bounds the wait for the server's `endpoint` event (a
// server that never announces one is broken, not slow).
const sseEndpointWait = 30 * time.Second

type sseResult struct {
	resp rpcResponse
	err  error
}

// sseTransport implements transport over the legacy SSE binding. It dials
// lazily on the first request, runs one reader goroutine over the GET
// stream for its whole life, and dies terminally when that stream ends —
// like a stdio server process exiting, it is not silently re-dialed.
type sseTransport struct {
	client  *http.Client // POSTs; the GET stream uses a no-timeout copy
	sseURL  string
	token   func() string
	headers map[string]string

	dialOnce sync.Once
	dialDone chan struct{} // closed when the dial outcome is known
	dialErr  error
	endpoint string

	mu       sync.Mutex
	pending  map[int64]chan sseResult
	notifier func(method string, params json.RawMessage)

	streamCancel context.CancelFunc
	streamDone   chan struct{} // closed when the GET stream ended
}

func newSSETransport(sseURL string) *sseTransport {
	if err := security.ValidateURL(sseURL, mcpSSRFPolicy()); err != nil {
		return nil
	}
	return &sseTransport{
		client:     &http.Client{Timeout: 60 * time.Second},
		sseURL:     sseURL,
		dialDone:   make(chan struct{}),
		pending:    map[int64]chan sseResult{},
		streamDone: make(chan struct{}),
	}
}

// NewSSE builds an MCP client over the legacy HTTP+SSE transport. It
// returns nil when the URL fails SSRF validation. The transport dies when
// its event stream ends; it does not re-dial.
func NewSSE(name, sseURL string) *Client {
	t := newSSETransport(sseURL)
	if t == nil {
		return nil
	}
	return newClient(name, t)
}

// NewSSEAuth is NewSSE with a Bearer token supplier (MCP OAuth; empty
// tokens are skipped).
func NewSSEAuth(name, sseURL string, token func() string) *Client {
	t := newSSETransport(sseURL)
	if t == nil {
		return nil
	}
	t.token = token
	return newClient(name, t)
}

// NewSSEAuthHeaders is NewSSEAuth with static request headers applied to
// both the event stream and every POST (structured MCP specs).
func NewSSEAuthHeaders(name, sseURL string, token func() string, headers map[string]string) *Client {
	t := newSSETransport(sseURL)
	if t == nil {
		return nil
	}
	t.token = token
	t.headers = headers
	return newClient(name, t)
}

func (t *sseTransport) setNotifier(fn func(string, json.RawMessage)) { t.notifier = fn }

func (t *sseTransport) applyAuth(req *http.Request) {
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

// ensureConnected dials once (the first caller wins) and waits for the
// `endpoint` event or the dial error.
func (t *sseTransport) ensureConnected(ctx context.Context) error {
	t.dialOnce.Do(t.dial)
	select {
	case <-t.dialDone:
		return t.dialErr
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(sseEndpointWait):
		return fmt.Errorf("mcp: sse: no endpoint event within %s", sseEndpointWait)
	}
}

// dial opens the GET event stream and starts the reader goroutine. The
// outcome lands in dialErr/dialDone when the endpoint event arrives (or
// the stream dies first).
func (t *sseTransport) dial() {
	ctx, cancel := context.WithCancel(context.Background())
	t.streamCancel = cancel

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.sseURL, nil)
	if err != nil {
		t.failDial(fmt.Errorf("mcp: sse: %w", err))
		cancel()
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	t.applyAuth(req)

	// The stream is intentionally long-lived: a client without a timeout,
	// governed by ctx.
	c := *t.client
	c.Timeout = 0
	resp, err := c.Do(req)
	if err != nil {
		t.failDial(fmt.Errorf("mcp: sse: connect: %w", err))
		cancel()
		return
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		t.failDial(fmt.Errorf("mcp: sse: connect returned %d: %s", resp.StatusCode, body))
		cancel()
		return
	}
	go t.readLoop(resp.Body)
}

// failDial records a dial failure and releases the waiters.
func (t *sseTransport) failDial(err error) {
	if t.dialErr == nil {
		t.dialErr = err
	}
	close(t.dialDone)
}

// readLoop parses the SSE event stream for its whole life: the `endpoint`
// event completes the dial, `message` (and unnamed) events carry JSON-RPC,
// every other named event (keep-alives, pings) is skipped. Stream end is
// terminal — pending requests fail and later ones are refused.
func (t *sseTransport) readLoop(body io.Reader) {
	defer t.streamEnded()

	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var name string
	var data []string
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			if ev := name; ev != "" || len(data) > 0 {
				t.handleEvent(ev, strings.Join(data, "\n"))
			}
			name, data = "", nil
			continue
		}
		if field, rest, ok := strings.Cut(line, ":"); ok {
			rest = strings.TrimPrefix(rest, " ")
			switch field {
			case "event":
				name = rest
			case "data":
				data = append(data, rest)
			}
		}
	}
}

// handleEvent dispatches one complete SSE event.
func (t *sseTransport) handleEvent(name, data string) {
	switch name {
	case "endpoint":
		if t.dialErr == nil && t.endpoint == "" {
			endpoint, err := t.resolveEndpoint(data)
			if err != nil {
				t.failDial(err)
				if t.streamCancel != nil {
					t.streamCancel()
				}
				return
			}
			t.endpoint = endpoint
			close(t.dialDone)
		}
	case "message", "": // unnamed events are message events per SSE
		t.handleMessage(data)
	}
}

// resolveEndpoint resolves the announced URI against the SSE URL (the
// reference servers send relative paths with a session id) and enforces
// same-origin — the stream must not redirect POSTs elsewhere.
func (t *sseTransport) resolveEndpoint(data string) (string, error) {
	base, err := url.Parse(t.sseURL)
	if err != nil {
		return "", fmt.Errorf("mcp: sse: parse %s: %w", t.sseURL, err)
	}
	ref, err := url.Parse(data)
	if err != nil {
		return "", fmt.Errorf("mcp: sse: parse endpoint %s: %w", data, err)
	}
	endpoint := base.ResolveReference(ref)
	sameOrigin := endpoint.Scheme == base.Scheme && endpoint.Host == base.Host
	if !sameOrigin {
		return "", fmt.Errorf("mcp: sse: endpoint origin %s does not match connection origin %s",
			endpoint.Scheme+"://"+endpoint.Host, base.Scheme+"://"+base.Host)
	}
	return endpoint.String(), nil
}

// handleMessage routes one JSON-RPC message off the stream: responses to
// pending requests by id, notifications to the notifier. Server→client
// requests (method and id both set) are dropped — this client solicits
// nothing.
func (t *sseTransport) handleMessage(data string) {
	data = strings.TrimSpace(data)
	if data == "" {
		return
	}
	var raw struct {
		ID     *int64          `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return // not JSON-RPC: keep-alive payload or garbage, skip
	}
	if raw.Method != "" {
		if raw.ID == nil && t.notifier != nil {
			t.notifier(raw.Method, raw.Params)
		}
		return
	}
	if raw.ID == nil {
		return
	}
	t.mu.Lock()
	ch := t.pending[*raw.ID]
	delete(t.pending, *raw.ID)
	t.mu.Unlock()
	if ch != nil {
		ch <- sseResult{resp: rpcResponse{ID: *raw.ID, Result: raw.Result, Error: raw.Error}}
	}
}

// streamEnded is the terminal path: every pending request fails, and
// later ones are refused once streamDone is observed.
func (t *sseTransport) streamEnded() {
	t.mu.Lock()
	for id, ch := range t.pending {
		ch <- sseResult{err: errSSEStreamClosed}
		delete(t.pending, id)
	}
	t.mu.Unlock()
	close(t.streamDone)
	// A stream that died before announcing the endpoint is a dial failure.
	t.dialOnce.Do(func() { t.failDial(errSSEStreamClosed) })
}

var errSSEStreamClosed = errors.New("mcp: sse: stream closed")

// dead reports whether the stream has ended.
func (t *sseTransport) dead() bool {
	select {
	case <-t.streamDone:
		return true
	default:
		return false
	}
}

// fixedLegacy pins the transport to the 2024-11-05 revision (legacyFixed).
func (t *sseTransport) fixedLegacy() bool { return true }

func (t *sseTransport) roundTrip(ctx context.Context, id int64, req []byte, _ roundTripOpts) (rpcResponse, error) {
	if err := t.ensureConnected(ctx); err != nil {
		return rpcResponse{}, err
	}
	if t.dead() {
		return rpcResponse{}, errSSEStreamClosed
	}
	ch := make(chan sseResult, 1)
	t.mu.Lock()
	t.pending[id] = ch
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.pending, id)
		t.mu.Unlock()
	}()

	if err := t.post(ctx, req); err != nil {
		return rpcResponse{}, err
	}
	select {
	case r := <-ch:
		return r.resp, r.err
	case <-ctx.Done():
		return rpcResponse{}, ctx.Err()
	case <-t.streamDone:
		return rpcResponse{}, errSSEStreamClosed
	}
}

func (t *sseTransport) send(req []byte) error {
	ctx := context.Background()
	if err := t.ensureConnected(ctx); err != nil {
		return err
	}
	return t.post(ctx, req)
}

// post delivers one JSON-RPC message to the endpoint. The server
// acknowledges without a body (202); responses arrive on the stream.
func (t *sseTransport) post(ctx context.Context, req []byte) error {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, bytes.NewReader(req))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	t.applyAuth(httpReq)
	resp, err := t.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("mcp: sse: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("mcp: sse: POST returned %d: %s", resp.StatusCode, body)
	}
	return nil
}

func (t *sseTransport) close() error {
	if t.streamCancel != nil {
		t.streamCancel()
	}
	return nil
}
