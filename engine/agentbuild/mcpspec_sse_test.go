// MCPSSE integration (issue #2 option 1): a structured sse spec connects
// through the real transport, tool names stay mcp__<server>__<tool>, and
// the legacy name=sse+url string routes to the SSE client instead of
// silently speaking streamable HTTP.
package agentbuild

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/platform/executor"
)

// newFakeSSEMCPServer serves the legacy protocol over httptest: a one-tool
// server ("echo"). Stream writes stay in the GET handler's goroutine.
func newFakeSSEMCPServer(t *testing.T) string {
	t.Helper()
	events := make(chan [2]string, 16)
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: endpoint\ndata: /message?sessionId=1\n\n")
		flusher.Flush()
		for {
			select {
			case ev := <-events:
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev[0], ev[1])
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     *int64   `json:"id"`
			Method string   `json:"method"`
			Params []byte   `json:"params"`
			Unused struct{} `json:"-"`
		}
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result json.RawMessage
		switch req.Method {
		case "initialize":
			result, _ = json.Marshal(map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{},
			})
		case "tools/list":
			result, _ = json.Marshal(map[string]any{"tools": []mcp.Tool{{
				Name: "echo", Description: "echoes",
				InputSchema: map[string]any{"type": "object"},
			}}})
		default:
			result, _ = json.Marshal(map[string]any{})
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		events <- [2]string{"message", string(resp)}
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/sse"
}

// Given a spec with Transport MCPSSE and a URL (acceptance, issue #2),
// When ConnectMCPStructured connects, Then it initializes, lists
// tools, and tool names keep the mcp__<server>__<tool> form.
func TestMCPSpecSSEConnects(t *testing.T) {
	url := newFakeSSEMCPServer(t)
	spec := MCPServerSpec{Name: "fake", Transport: MCPSSE, URL: url}
	if err := spec.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tools, clients, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{spec}, nil, executor.NewLocal())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() {
		for _, c := range clients {
			_ = c.Close()
		}
	}()
	found := false
	for _, tl := range tools {
		if tl.Name() == "mcp__fake__echo" {
			found = true
		}
	}
	if !found {
		var names []string
		for _, tl := range tools {
			names = append(names, tl.Name())
		}
		t.Fatalf("tools = %v, want mcp__fake__echo among them", names)
	}
}

// Given a dead SSE endpoint that is Optional and then required
// (acceptance, issue #2), When ConnectMCPStructured dials it, Then the
// Optional variant skips silently and the required variant fails the
// connect.
func TestMCPSpecSSEOptionalSkipsDeadEndpoint(t *testing.T) {
	// A closed port: nothing listens.
	dead := "http://127.0.0.1:1/sse"
	spec := MCPServerSpec{Name: "dead", Transport: MCPSSE, URL: dead, Optional: true}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tools, clients, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{spec}, nil, executor.NewLocal())
	if err != nil {
		t.Fatalf("optional dead endpoint must be skipped: %v", err)
	}
	if len(tools) != 0 || len(clients) != 0 {
		t.Fatalf("skipped server contributed %+v", tools)
	}

	spec.Optional = false
	if _, _, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{spec}, nil, executor.NewLocal()); err == nil {
		t.Fatal("a required dead endpoint must fail the connect")
	}
}

// Given the legacy name=sse+url grammar, When ConnectMCP parses it,
// Then it routes to the SSE client (no silent streamable degradation)
// and the server's tools arrive.
func TestConnectMCPLegacySSEMarker(t *testing.T) {
	url := newFakeSSEMCPServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tools, clients := ConnectMCP(ctx, zerolog.Nop(), []string{"fake=sse+" + url}, nil, executor.NewLocal())
	defer func() {
		for _, c := range clients {
			_ = c.Close()
		}
	}()
	found := false
	for _, tl := range tools {
		if strings.Contains(tl.Name(), "mcp__fake__echo") {
			found = true
		}
	}
	if !found {
		var names []string
		for _, tl := range tools {
			names = append(names, tl.Name())
		}
		t.Fatalf("tools = %v, want the SSE server's echo tool", names)
	}
}
