package mcp

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// Given tools built against a working server whose pipes are then closed,
// When the tool, resource-tool, and prompt-tool closures invoke, Then
// every closure takes its error branch instead of hanging.
func TestToolClosuresAfterClose(t *testing.T) {
	// Build tools against a working fake server, then close the pipes so
	// every closure's error branch runs.
	w, r := startFakeServer(t, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "initialize":
			return map[string]any{"protocolVersion": "2024-11-05"}, nil
		case "tools/list":
			return map[string]any{"tools": []map[string]any{{
				"name": "echo", "description": "echo",
				"inputSchema": map[string]any{"type": "object"},
			}}}, nil
		default:
			return map[string]any{}, nil
		}
	})
	client := NewClient("gone", w, r, nil)
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	tools, err := client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	core := client.AsTools("gone", tools)
	resTools := client.AsResourceTools("gone")
	promptTools := client.AsPromptTools("gone")
	// Close the pipe writer so every subsequent request fails.
	if closer, ok := w.(io.Closer); ok {
		_ = closer.Close()
	}

	if _, err := core[0].Invoke(t.Context(), map[string]any{}); err == nil {
		t.Error("expected invoke error after close")
	}
	for _, tool := range resTools {
		if _, err := tool.Invoke(t.Context(), map[string]any{"uri": "x"}); err == nil {
			t.Error("expected resource tool error after close")
		}
	}
	for _, tool := range promptTools {
		if _, err := tool.Invoke(t.Context(), map[string]any{"name": "x"}); err == nil {
			t.Error("expected prompt tool error after close")
		}
	}
}

// Given a server with empty resources and prompts lists, When the
// resource and prompt list tools invoke, Then each reports a "(no
// resources)" / "(no prompts...)" placeholder.
func TestEmptyResourceAndPromptLists(t *testing.T) {
	w, r := startFakeServer(t, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "initialize":
			return map[string]any{"protocolVersion": "2024-11-05"}, nil
		case "resources/list":
			return map[string]any{"resources": []any{}}, nil
		case "prompts/list":
			return map[string]any{"prompts": []any{}}, nil
		default:
			return map[string]any{}, nil
		}
	})
	client := NewClient("empty", w, r, nil)
	defer client.Close()
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	resTools := client.AsResourceTools("empty")
	out, err := resTools[0].Invoke(t.Context(), map[string]any{})
	if err != nil || out.Content != "(no resources)" {
		t.Fatalf("empty resources = %+v %v", out, err)
	}
	promptTools := client.AsPromptTools("empty")
	out2, err := promptTools[0].Invoke(t.Context(), map[string]any{})
	if err != nil || !strings.Contains(out2.Content, "(no prompts") {
		t.Fatalf("empty prompts = %+v %v", out2, err)
	}
}

// Given a tool whose input schema is a non-object type, When AsTool
// wraps it and the wrapped tool invokes, Then the call still round-trips
// and returns the text content.
func TestAsToolNonObjectSchema(t *testing.T) {
	w, r := startFakeServer(t, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "initialize":
			return map[string]any{"protocolVersion": "2024-11-05"}, nil
		case "tools/list":
			return map[string]any{"tools": []map[string]any{{
				"name": "loose", "description": "no object schema",
				"inputSchema": map[string]any{"type": "string"},
			}}}, nil
		case "tools/call":
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}}, nil
		}
		return map[string]any{}, nil
	})
	client := NewClient("loose", w, r, nil)
	defer client.Close()
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	tools, err := client.ListTools(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	core := client.AsTools("loose", tools)
	if len(core) != 1 {
		t.Fatalf("tools = %d", len(core))
	}
	res, err := core[0].Invoke(t.Context(), map[string]any{})
	if err != nil || res.Content != "ok" {
		t.Fatalf("invoke = %+v %v", res, err)
	}
}
