// A minimal stdio MCP server for the live smoke suite: one tool, mcp_echo,
// which prefixes its input. Driven by the engine's MCP client over
// JSON-RPC 2.0 on stdin/stdout.

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func write(w *json.Encoder, id json.RawMessage, result any) {
	resp := map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
	_ = w.Encode(resp)
}

func writeErr(w *json.Encoder, id json.RawMessage, code int, msg string) {
	resp := map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg}}
	_ = w.Encode(resp)
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	w := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			write(w, req.ID, map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "smoke-mcp", "version": "1.0.0"},
			})
		case "notifications/initialized":
			// notification: no id, no response
		case "tools/list":
			write(w, req.ID, map[string]any{"tools": []any{
				map[string]any{
					"name":        "mcp_echo",
					"description": "Echo the given text back, prefixed with mcp-echo:.",
					"inputSchema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"text": map[string]any{"type": "string"},
						},
						"required": []string{"text"},
					},
				},
			}})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Name != "mcp_echo" {
				writeErr(w, req.ID, -32602, "unknown tool "+p.Name)
				continue
			}
			text, _ := p.Arguments["text"].(string)
			write(w, req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "mcp-echo: " + text}},
			})
		default:
			if len(req.ID) > 0 {
				writeErr(w, req.ID, -32601, "method not found: "+req.Method)
			}
		}
	}
	_ = fmt.Sprint()
}
