// Structured MCP server specs (spec 2026-12-09 §6.2): the superset of
// the name=command strings — transport, args, env, headers. Converted to
// clients in ConnectMCPStructured.

package agentbuild

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/settings"
)

// MCPTransport selects the client transport.
type MCPTransport string

const (
	MCPStdio MCPTransport = "stdio"
	MCPHTTP  MCPTransport = "http"
)

// MCPServerSpec is one structured MCP server definition: stdio carries
// Command/Args/Env; http carries URL/Headers (plus the OAuth token from
// the secrets store when present). "sse" is rejected — the mcp package
// has no SSE transport, and an accepted-but-degraded constant would lie.
type MCPServerSpec struct {
	Name      string
	Transport MCPTransport
	Command   string            // stdio
	Args      []string          // stdio
	Env       map[string]string // stdio
	URL       string            // http
	Headers   map[string]string // http
}

// Validate checks the spec's shape ahead of any connection attempt.
func (s MCPServerSpec) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("mcp spec: empty name")
	}
	switch s.Transport {
	case MCPStdio:
		if s.Command == "" {
			return fmt.Errorf("mcp spec %s: stdio transport needs Command", s.Name)
		}
	case MCPHTTP:
		if s.URL == "" {
			return fmt.Errorf("mcp spec %s: http transport needs URL", s.Name)
		}
	case "sse":
		return fmt.Errorf("mcp spec %s: sse transport not supported yet (streamable http only)", s.Name)
	default:
		return fmt.Errorf("mcp spec %s: unknown transport %q", s.Name, s.Transport)
	}
	return nil
}

// ConnectMCPStructured connects the structured specs — the same
// initialize/list/as-tools flow ConnectMCP runs, with the structured
// fields honored (args split, env via the sh -c prefix, headers on every
// request).
func ConnectMCPStructured(ctx context.Context, log zerolog.Logger, specs []MCPServerSpec, st settings.Source, x executor.Executor) ([]coretools.Tool, []*mcp.Client, error) {
	var out []coretools.Tool
	var clients []*mcp.Client
	for _, spec := range specs {
		if err := spec.Validate(); err != nil {
			return nil, nil, err
		}
		var client *mcp.Client
		if spec.Transport == MCPHTTP {
			var token func() string
			if st != nil {
				secret := mcp.McpTokenSecretPrefix + spec.Name + "_token"
				if st.HasSecret(secret) {
					token = func() string { return st.GetSecret(secret) }
				}
			}
			client = mcp.NewStreamableHTTPAuthHeaders(spec.Name, spec.URL, token, spec.Headers)
		} else {
			client = mcp.NewStdioWithExecutor(x, spec.Name, "sh", "-c", mcp.CommandWithEnv(spec.Env, spec.Command, spec.Args))
		}
		if client == nil {
			return nil, nil, fmt.Errorf("mcp spec %s: failed to start", spec.Name)
		}
		if err := client.Initialize(ctx); err != nil {
			return nil, nil, fmt.Errorf("mcp spec %s: initialize: %w", spec.Name, err)
		}
		list, err := client.ListTools(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("mcp spec %s: tools/list: %w", spec.Name, err)
		}
		clients = append(clients, client)
		out = append(out, client.AsTools(spec.Name, list)...)
		out = append(out, client.AsResourceTools(spec.Name)...)
		out = append(out, client.AsPromptTools(spec.Name)...)
		log.Info().Str("name", spec.Name).Str("transport", string(spec.Transport)).Int("tools", len(list)).Msg("connected MCP server (structured)")
	}
	return out, clients, nil
}
