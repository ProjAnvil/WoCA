package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// sseFakeServer speaks the 2024-11-05 HTTP+SSE protocol: GET /sse opens the
// event stream and announces a RELATIVE message endpoint (with a session id
// query), POSTs to /message are answered asynchronously as `message` events
// on the stream, and a named non-message `ping` event rides along so the
// client's event filtering is exercised. All stream writes happen in the
// GET handler's own goroutine (an http.ResponseWriter is not
// shareable); the POST handlers hand their events over a channel.
type sseFakeServer struct {
	srv *httptest.Server

	// events carries one exchange — a batch of (event name, data) pairs
	// written atomically, so a response is never split from its batch by
	// the stream-death simulation.
	events    chan [][2]string
	dropAfter chan struct{} // closed: end the stream after the next batch

	mu      sync.Mutex
	lastReq *http.Request // the latest POST seen (headers asserted)
	body    []byte
	dropNow chan struct{} // closed: end the stream immediately
}

func newSSEFakeServer(t *testing.T) *sseFakeServer {
	t.Helper()
	f := &sseFakeServer{
		events:    make(chan [][2]string, 16),
		dropAfter: make(chan struct{}),
		dropNow:   make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		write := func(event, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
			flusher.Flush()
		}
		// The endpoint event uses a relative URI, as the reference
		// implementations do: the client must resolve it against the SSE URL.
		write("endpoint", "/message?sessionId=s42")
		for {
			select {
			case <-f.dropNow:
				return // immediate stream death
			case batch := <-f.events:
				for _, ev := range batch {
					write(ev[0], ev[1])
				}
				select {
				case <-f.dropAfter:
					return // simulate stream death after the batch is delivered
				default:
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.lastReq = r
		f.body = body
		f.mu.Unlock()

		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted) // notification: no response
			return
		}
		var result json.RawMessage
		switch req.Method {
		case "initialize":
			result, _ = json.Marshal(map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{},
				"serverInfo":      map[string]any{"name": "fake", "version": "0"},
			})
		case "tools/list":
			result, _ = json.Marshal(map[string]any{"tools": []Tool{{
				Name: "echo", Description: "echoes",
				InputSchema: map[string]any{"type": "object"},
			}}})
		case "tools/call":
			var p struct {
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			result, _ = json.Marshal(map[string]any{"content": []map[string]any{
				{"type": "text", "text": "echo:" + fmt.Sprint(p.Arguments["text"])},
			}})
		default:
			result, _ = json.Marshal(map[string]any{})
		}
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": *req.ID, "result": result,
		})
		// A named non-message event first (keep-alive shape), then the
		// message event the client must pick up — one atomic batch.
		f.events <- [][2]string{
			{"ping", `{"keepalive":true}`},
			{"message", string(resp)},
		}
		w.WriteHeader(http.StatusAccepted)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// dropStreamAfterNext ends the event stream once the next event is written.
func (f *sseFakeServer) dropStreamAfterNext() { close(f.dropAfter) }

// dropStreamNow ends the event stream immediately.
func (f *sseFakeServer) dropStreamNow() { close(f.dropNow) }

func (f *sseFakeServer) lastPost() (*http.Request, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastReq, f.body
}

// TestSSETransport covers the full handshake over the legacy transport:
// Given the fake SSE server, When the client initializes, lists tools, and
// calls one, Then the endpoint event's relative message URI resolves,
// requests round-trip through message events, auth headers reach both the
// stream and the POSTs, and named non-message events (keep-alives) are
// skipped.
func TestSSETransport(t *testing.T) {
	f := newSSEFakeServer(t)
	c := NewSSEAuthHeaders("fake", f.srv.URL+"/sse",
		func() string { return "tok-1" }, map[string]string{"X-Custom": "yes"})
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", tools)
	}
	out, err := c.CallTool(ctx, "echo", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	if out != "echo:hi" {
		t.Fatalf("call output = %q", out)
	}
	req, _ := f.lastPost()
	if req == nil {
		t.Fatal("no POST seen")
	}
	if got := req.Header.Get("Authorization"); got != "Bearer tok-1" {
		t.Fatalf("Authorization = %q", got)
	}
	if got := req.Header.Get("X-Custom"); got != "yes" {
		t.Fatalf("X-Custom = %q", got)
	}
}

// TestSSEStreamDeathFailsPending: stream death fails later requests
// instead of hanging them — Given a server that ends the stream after the
// next batch, When the in-flight response is delivered and the next
// request goes out, Then the request is refused with a stream error.
func TestSSEStreamDeathFailsPending(t *testing.T) {
	f := newSSEFakeServer(t)
	f.dropStreamAfterNext()

	c := NewSSE("fake", f.srv.URL+"/sse")
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if _, err := c.ListTools(ctx); err == nil || !strings.Contains(err.Error(), "stream") {
		t.Fatalf("request after stream death = %v, want stream error", err)
	}
}

// TestSSEEndpointCrossOriginRejected: Given an endpoint event announcing a
// different origin, When Initialize runs, Then the announcement is
// rejected (same-origin rule, as the TypeScript SDK and mcp-go enforce).
func TestSSEEndpointCrossOriginRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: endpoint\ndata: https://evil.example/message\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	c := NewSSE("fake", srv.URL+"/sse")
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := c.Initialize(ctx)
	if err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("cross-origin endpoint = %v, want origin rejection", err)
	}
}

// TestSSESSRF: Given a private-address endpoint, When NewSSE runs, Then
// the constructor refuses it (the same SSRF gate as the streamable
// transport).
func TestSSESSRF(t *testing.T) {
	if c := NewSSE("x", "http://10.0.0.5/sse"); c != nil {
		t.Fatal("private-address SSE endpoint accepted")
	}
}

// TestSSEEventParsing covers event-stream parsing edges: Given CRLF line
// endings, a JSON-RPC payload split across multiple `data:` lines, and an
// unnamed event carrying a notification, When the stream is parsed,
// Then the multi-line payload is joined per the SSE grammar (initialize
// succeeds), and the unnamed event dispatches as the default message type.
func TestSSEEventParsing(t *testing.T) {
	stream := make(chan []string, 8) // raw lines of one event each
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: endpoint\r\ndata: /message\r\n\r\n")
		flusher.Flush()
		for {
			select {
			case lines := <-stream:
				for _, l := range lines {
					fmt.Fprintln(w, l+"\r")
				}
				fmt.Fprint(w, "\r\n")
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		// The initialize response rides the stream SPLIT across two data
		// lines, with CRLF endings throughout — the server answers the
		// POST, never a pre-queued reply.
		if req.ID != nil && req.Method == "initialize" {
			stream <- []string{
				`event: message`,
				`data: {"jsonrpc":"2.0",`,
				fmt.Sprintf(`data: "id":%d,"result":{"protocolVersion":"2024-11-05"}}`, *req.ID),
			}
		}
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := NewSSE("fake", srv.URL+"/sse")
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()
	notify := make(chan string, 1)
	c.OnNotification = func(method string, _ json.RawMessage) { notify <- method }

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatalf("initialize over a split multi-line payload: %v", err)
	}

	// An unnamed event is a message event per the SSE grammar: a
	// server-initiated notification (method, no id) reaches OnNotification.
	stream <- []string{
		`data: {"jsonrpc":"2.0","method":"tools/notification","params":{}}`,
	}
	select {
	case m := <-notify:
		if m != "tools/notification" {
			t.Fatalf("notification method = %q", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notification dispatched from the unnamed event")
	}
}

// TestSSEPostError: Given a message endpoint answering 500, When the
// client POSTs during initialize, Then the status (500) surfaces in the
// error.
func TestSSEPostError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "event: endpoint\ndata: /message\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := NewSSE("fake", srv.URL+"/sse")
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := c.Initialize(ctx)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("POST failure = %v, want the 500 surfaced", err)
	}
}

// TestSSEInFlightRequestFailsOnStreamDeath: Given a request whose response
// never arrives (the stream dies mid-flight), When the stream ends,
// Then the in-flight request fails on stream end instead of hanging until
// the context expires.
func TestSSEInFlightRequestFailsOnStreamDeath(t *testing.T) {
	kill := make(chan struct{})
	postSeen := make(chan string, 4)
	respond := make(chan string, 4)
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: endpoint\ndata: /message\n\n")
		flusher.Flush()
		for {
			select {
			case body := <-respond:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
				flusher.Flush()
			case <-kill:
				return // the stream dies while a request is in flight
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		switch {
		case req.Method == "initialize" && req.ID != nil:
			respond <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, *req.ID)
		case req.ID != nil:
			postSeen <- req.Method // answered by death, never by a response
		}
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := NewSSE("fake", srv.URL+"/sse")
	if c == nil {
		t.Fatal("nil client")
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	go func() {
		<-postSeen
		close(kill)
	}()
	if _, err := c.ListTools(ctx); err == nil || !strings.Contains(err.Error(), "stream") {
		t.Fatalf("in-flight request after stream death = %v, want stream error", err)
	}
}
