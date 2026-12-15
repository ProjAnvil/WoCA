package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
)

// sandboxGateErr reports the refusal MCP stdio surfaces raise during
// sandboxed runs: the servers are host processes spawned at build time
// and cannot follow a per-run sandbox (design §4.5 / §10.2 M-8), so the
// tools refuse instead of silently talking to a host process.
func sandboxGateErr(ctx context.Context) error {
	if x, ok := runexec.RunExecutorFrom(ctx); ok && executor.IsSandbox(x) {
		return fmt.Errorf("MCP stdio servers are not available during sandboxed runs: %w", executor.ErrSandboxUnsupported)
	}
	return nil
}

// AsTool converts an MCP tool into a langchain Tool, namespaced
// mcp__<server>__<tool>.
func (c *Client) AsTool(serverName string, t Tool) coretools.Tool {
	name := fmt.Sprintf("mcp__%s__%s", serverName, t.Name)
	s := normalizeSchema(t.InputSchema)
	tool, err := coretools.NewFunc(name, t.Description, s,
		func(ctx context.Context, input map[string]any) (coretools.Result, error) {
			if err := sandboxGateErr(ctx); err != nil {
				return coretools.Result{}, err
			}
			out, err := c.callTool(ctx, t, input, nil, "")
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: out}, nil
		})
	if err != nil {
		// Fall back to a permissive object schema on validation failure.
		tool, _ = coretools.NewFunc(name, t.Description, permissiveSchema(),
			func(ctx context.Context, input map[string]any) (coretools.Result, error) {
				if err := sandboxGateErr(ctx); err != nil {
					return coretools.Result{}, err
				}
				out, err := c.callTool(ctx, t, input, nil, "")
				if err != nil {
					return coretools.Result{}, err
				}
				return coretools.Result{Content: out}, nil
			})
	}
	return tool
}

// AsTools converts all server tools.
func (c *Client) AsTools(serverName string, tools []Tool) []coretools.Tool {
	out := make([]coretools.Tool, 0, len(tools))
	for _, t := range tools {
		out = append(out, c.AsTool(serverName, t))
	}
	return out
}

// normalizeSchema coerces an MCP inputSchema into a valid langchain
// schema.Schema (which is itself a map[string]any).
func normalizeSchema(input map[string]any) schema.Schema {
	s := schema.Schema(input)
	if typ, _ := s["type"].(string); typ != "object" {
		return permissiveSchema()
	}
	if _, ok := s["properties"]; !ok {
		// No declared properties: the MCP server owns the argument contract.
		// An empty properties object alone would forbid every field under
		// langchain v0.16.0's strict argument validation, so the wrapper
		// passes arguments through instead.
		s = permissiveSchema()
	}
	return s
}

// permissiveSchema is an object schema that accepts any fields.
func permissiveSchema() schema.Schema {
	s := schema.Object(map[string]schema.Schema{})
	s["additionalProperties"] = true
	return s
}

// AsResourceTools returns list/read resource tools for a server.
func (c *Client) AsResourceTools(serverName string) []coretools.Tool {
	list, err := coretools.NewFunc(
		"mcp__"+serverName+"__resources",
		"List the resources exposed by MCP server "+serverName,
		schema.Object(map[string]schema.Schema{}),
		func(ctx context.Context, input map[string]any) (coretools.Result, error) {
			if err := sandboxGateErr(ctx); err != nil {
				return coretools.Result{}, err
			}
			resources, err := c.ListResources(ctx)
			if err != nil {
				return coretools.Result{}, err
			}
			if len(resources) == 0 {
				return coretools.Result{Content: "(no resources)"}, nil
			}
			var b strings.Builder
			for _, r := range resources {
				fmt.Fprintf(&b, "- %s (%s)\n", r.URI, r.Name)
			}
			return coretools.Result{Content: b.String()}, nil
		})
	if err != nil {
		panic(err)
	}
	read, err := coretools.NewFunc(
		"mcp__"+serverName+"__resource",
		"Read an MCP resource by URI from server "+serverName,
		schema.Object(map[string]schema.Schema{"uri": schema.String("resource URI")}, "uri"),
		func(ctx context.Context, input map[string]any) (coretools.Result, error) {
			if err := sandboxGateErr(ctx); err != nil {
				return coretools.Result{}, err
			}
			uri, _ := input["uri"].(string)
			text, err := c.ReadResource(ctx, uri)
			if err != nil {
				return coretools.Result{}, err
			}
			return coretools.Result{Content: text}, nil
		})
	if err != nil {
		panic(err)
	}
	return []coretools.Tool{list, read}
}
