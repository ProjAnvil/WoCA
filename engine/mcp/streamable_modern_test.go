// Stateless-era (2026-07-28) streamable HTTP behavior: required
// request-metadata headers, x-mcp-header mirroring, the 400-body era
// fallback, and the subscriptions/listen notification stream.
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

// modernHTTPServer serves a stateless 2026-07-28 endpoint and records what
// each POST carried. serve reads the body once and dispatches; extra
// handlers (like a subscriptions/listen streamer) hook in through onListen.
type modernHTTPServer struct {
	mu       sync.Mutex
	gotGET   bool
	requests []modernHTTPRequest
	onListen func(w http.ResponseWriter, r *http.Request, id int64) bool
}

type modernHTTPRequest struct {
	ID      int64           `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Headers http.Header
}

func (s *modernHTTPServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.mu.Lock()
		s.gotGET = true
		s.mu.Unlock()
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req modernHTTPRequest
	_ = json.Unmarshal(body, &req)
	req.Headers = r.Header.Clone()
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()

	if req.Method == "subscriptions/listen" && s.onListen != nil {
		if s.onListen(w, r, req.ID) {
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	switch req.Method {
	case "server/discover":
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","supportedVersions":["2026-07-28"]}}`, req.ID)
	case "tools/list":
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","tools":[`+
			`{"name":"exec","description":"d","inputSchema":{"type":"object","properties":{`+
			`"region":{"type":"string","x-mcp-header":"Region"},`+
			`"label":{"type":"string","x-mcp-header":"Label"},`+
			`"retries":{"type":"integer","x-mcp-header":"Retries"},`+
			`"dry":{"type":"boolean","x-mcp-header":"Dry"},`+
			`"nested":{"type":"object","properties":{"deep":{"type":"string","x-mcp-header":"Deep"}}},`+
			`"query":{"type":"string"}}}},`+
			`{"name":"bad_annotation","description":"d","inputSchema":{"type":"object","properties":{`+
			`"arr":{"type":"array","items":{"type":"string","x-mcp-header":"Arr"}}}}}`+
			`]}}`, req.ID)
	case "tools/call":
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","content":[{"type":"text","text":"ok"}]}}`, req.ID)
	default:
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"unknown"}}`, req.ID)
	}
}

// TestStreamableModernHeaders: Given a stateless 2026-07-28 server, When
// the client initializes, lists tools, and calls one, Then every POST
// mirrors the required metadata headers (MCP-Protocol-Version, Mcp-Method,
// Mcp-Name), mirrors x-mcp-header tool parameters into Mcp-Param-* headers
// (Base64 sentinel for unsafe values, nested paths included, unannotated
// params untouched), never threads a session id, and tools with invalid
// annotations are excluded.
func TestStreamableModernHeaders(t *testing.T) {
	s := &modernHTTPServer{}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	defer srv.Close()

	client := NewStreamableHTTP("woca", srv.URL)
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.Era() != "2026-07-28" {
		t.Fatalf("Era = %q", client.Era())
	}
	tools, err := client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The invalid annotation (under items) drops the whole tool over HTTP.
	if len(tools) != 1 || tools[0].Name != "exec" {
		t.Fatalf("tools = %+v, want only exec", tools)
	}

	out, err := client.CallTool(t.Context(), "exec", map[string]any{
		"region":  "us-west1",
		"label":   "Hello, 世界",
		"retries": 3,
		"dry":     true,
		"nested":  map[string]any{"deep": "d1"},
		"query":   "SELECT 1",
	})
	if err != nil || out != "ok" {
		t.Fatalf("CallTool = %q err=%v", out, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gotGET {
		t.Fatal("stateless era must not GET")
	}
	var call *modernHTTPRequest
	for i := range s.requests {
		if s.requests[i].Method == "tools/call" {
			call = &s.requests[i]
		}
	}
	if call == nil {
		t.Fatal("no tools/call recorded")
	}
	h := call.Headers
	if h.Get("MCP-Protocol-Version") != "2026-07-28" {
		t.Fatalf("MCP-Protocol-Version = %q", h.Get("MCP-Protocol-Version"))
	}
	if h.Get("Mcp-Method") != "tools/call" {
		t.Fatalf("Mcp-Method = %q", h.Get("Mcp-Method"))
	}
	if h.Get("Mcp-Name") != "exec" {
		t.Fatalf("Mcp-Name = %q", h.Get("Mcp-Name"))
	}
	if h.Get("Mcp-Session-Id") != "" {
		t.Fatalf("session header sent: %q", h.Get("Mcp-Session-Id"))
	}
	if h.Get("Mcp-Param-Region") != "us-west1" {
		t.Fatalf("Mcp-Param-Region = %q", h.Get("Mcp-Param-Region"))
	}
	// Non-ASCII values use the Base64 sentinel.
	if !strings.HasPrefix(h.Get("Mcp-Param-Label"), "=?base64?") || !strings.HasSuffix(h.Get("Mcp-Param-Label"), "?=") {
		t.Fatalf("Mcp-Param-Label = %q, want base64 sentinel", h.Get("Mcp-Param-Label"))
	}
	if h.Get("Mcp-Param-Retries") != "3" {
		t.Fatalf("Mcp-Param-Retries = %q", h.Get("Mcp-Param-Retries"))
	}
	if h.Get("Mcp-Param-Dry") != "true" {
		t.Fatalf("Mcp-Param-Dry = %q", h.Get("Mcp-Param-Dry"))
	}
	if h.Get("Mcp-Param-Deep") != "d1" {
		t.Fatalf("Mcp-Param-Deep = %q (nested property path)", h.Get("Mcp-Param-Deep"))
	}
	if h.Get("Mcp-Param-Query") != "" {
		t.Fatalf("unannotated parameter mirrored: %q", h.Get("Mcp-Param-Query"))
	}
	// The body's _meta protocolVersion matches the header.
	var p struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(call.Params, &p); err != nil {
		t.Fatal(err)
	}
	if p.Meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" {
		t.Fatalf("body _meta protocolVersion = %v", p.Meta["io.modelcontextprotocol/protocolVersion"])
	}
}

// TestStreamableModernListen: Given a server streaming the acknowledged
// filter and a change notification over subscriptions/listen, When Listen
// runs, Then the acknowledgment arrives before the change notification
// (SSE comment keep-alives ignored), Listen returns after cancel, and a
// GET must never occur.
func TestStreamableModernListen(t *testing.T) {
	s := &modernHTTPServer{
		onListen: func(w http.ResponseWriter, r *http.Request, id int64) bool {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/subscriptions/acknowledged\",\"params\":{\"notifications\":{\"toolsListChanged\":true}}}\n\n")
			fmt.Fprintf(w, ":\r\n") // SSE comment keep-alive: must be ignored
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
			flusher.Flush()
			<-r.Context().Done() // keep the stream open until the client cancels
			return true
		},
	}
	notified := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	defer srv.Close()

	client := NewStreamableHTTP("woca", srv.URL)
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	client.OnNotification = func(method string, params json.RawMessage) {
		notified <- method
	}
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- client.Listen(ctx) }()

	deadline := time.After(3 * time.Second)
	sawAck := false
	for {
		select {
		case m := <-notified:
			switch m {
			case "notifications/subscriptions/acknowledged":
				sawAck = true
			case "notifications/tools/list_changed":
				if !sawAck {
					t.Fatal("list_changed arrived before the acknowledgment")
				}
				goto done
			default:
				t.Fatalf("unexpected notification %q", m)
			}
		case <-deadline:
			t.Fatal("no notification received")
		}
	}
done:
	cancel()
	select {
	case <-errCh:
	case <-time.After(3 * time.Second):
		t.Fatal("listen did not return after cancel")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gotGET {
		t.Fatal("stateless listen must POST, not GET")
	}
}

// TestStreamable400NonModernBodyFallsBack: Given a probe answered 400
// with a body that is not a recognized modern JSON-RPC error, When
// Initialize runs, Then the body identifies a legacy server and the client
// completes the initialize handshake instead (discover then initialize).
func TestStreamable400NonModernBodyFallsBack(t *testing.T) {
	var methods []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		methods = append(methods, req.Method)
		mu.Unlock()
		switch req.Method {
		case "server/discover":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, "legacy gateway: use initialize")
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2025-06-18"}}`, req.ID)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, req.ID)
		}
	}))
	defer srv.Close()

	client := NewStreamableHTTP("woca", srv.URL)
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.Era() != "2024-11-05" {
		t.Fatalf("Era = %q, want legacy fallback", client.Era())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) < 2 || methods[0] != "server/discover" || methods[1] != "initialize" {
		t.Fatalf("methods = %v, want discover then initialize", methods)
	}
}

// TestParamHeaderValidation covers the x-mcp-header constraint matrix:
// Given schemas with valid top-level and nested annotations plus invalid
// ones (wrong type, untyped, under items or oneOf, empty or non-token
// names, case-insensitive duplicates), When validateParamHeaders runs,
// Then only the valid shapes pass.
func TestParamHeaderValidation(t *testing.T) {
	prop := func(typ, hdr string) map[string]any {
		m := map[string]any{"type": typ}
		if hdr != "" {
			m["x-mcp-header"] = hdr
		}
		return m
	}
	cases := []struct {
		name   string
		schema map[string]any
		wantOK bool
	}{
		{"valid string", map[string]any{"type": "object", "properties": map[string]any{"r": prop("string", "Region")}}, true},
		{"valid nested", map[string]any{"type": "object", "properties": map[string]any{
			"outer": map[string]any{"type": "object", "properties": map[string]any{"deep": prop("string", "Deep")}}}}, true},
		{"number type", map[string]any{"type": "object", "properties": map[string]any{"r": prop("number", "Num")}}, false},
		{"untyped", map[string]any{"type": "object", "properties": map[string]any{"r": prop("", "X")}}, false},
		{"under items", map[string]any{"type": "object", "properties": map[string]any{
			"arr": map[string]any{"type": "array", "items": prop("string", "Arr")}}}, false},
		{"under oneOf", map[string]any{"type": "object", "oneOf": []any{
			map[string]any{"type": "object", "properties": map[string]any{"r": prop("string", "One")}}}}, false},
		{"empty name", map[string]any{"type": "object", "properties": map[string]any{
			"r": map[string]any{"type": "string", "x-mcp-header": ""}}}, false},
		{"bad token", map[string]any{"type": "object", "properties": map[string]any{"r": prop("string", "Bad Name")}}, false},
		{"case-insensitive duplicate", map[string]any{"type": "object", "properties": map[string]any{
			"a": prop("string", "Region"), "b": prop("string", "REGION")}}, false},
		{"no annotations", map[string]any{"type": "object", "properties": map[string]any{"q": prop("string", "")}}, true},
	}
	for _, tc := range cases {
		_, ok := validateParamHeaders(tc.schema)
		if ok != tc.wantOK {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.wantOK)
		}
	}
}

// TestParamHeaderValuesAndEncoding covers extraction and header encoding:
// Given header specs over flat and nested paths, When paramHeaderValues
// extracts from arguments, Then values trim into headers, whitespace
// forces the Base64 sentinel, absent paths omit the header, empty specs
// yield nil — and encodeHeaderValue passes plain ASCII while escaping
// sentinel lookalikes.
func TestParamHeaderValuesAndEncoding(t *testing.T) {
	specs := []paramHeader{
		{path: []string{"region"}, header: "Region"},
		{path: []string{"nested", "deep"}, header: "Deep"},
	}
	got := paramHeaderValues(specs, map[string]any{
		"region":  "us-west1",
		"nested":  map[string]any{"deep": " padded "},
		"missing": "x",
	})
	if got["Mcp-Param-Region"] != "us-west1" {
		t.Fatalf("Region = %q", got["Mcp-Param-Region"])
	}
	// Leading/trailing whitespace forces the Base64 sentinel.
	if !strings.HasPrefix(got["Mcp-Param-Deep"], "=?base64?") {
		t.Fatalf("Deep = %q, want base64 sentinel", got["Mcp-Param-Deep"])
	}
	if _, ok := got["Mcp-Param-Missing"]; ok {
		t.Fatal("absent path must omit the header")
	}
	if got := paramHeaderValues(nil, map[string]any{"a": "b"}); got != nil {
		t.Fatalf("no specs = %v, want nil", got)
	}
	if got := encodeHeaderValue("=?base64?literal?="); !strings.HasPrefix(got, "=?base64?") || got == "=?base64?literal?=" {
		t.Fatalf("sentinel lookalike = %q", got)
	}
	if got := encodeHeaderValue("plain-ascii"); got != "plain-ascii" {
		t.Fatalf("plain = %q", got)
	}
}
