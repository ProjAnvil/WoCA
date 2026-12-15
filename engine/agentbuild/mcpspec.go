// Structured MCP server specs (spec 2026-12-09 §6.2): the superset of
// the name=command strings — transport, args, env, headers. Converted to
// clients in ConnectMCPStructured.

package agentbuild

import (
	"context"
	"fmt"
	"sync"
	"time"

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
	// MCPSSE is the deprecated 2024-11-05 "HTTP with SSE" binding (GET
	// event stream + POST endpoint). Deployed fleets still speak only it;
	// the transport choice is explicit — no POST-then-GET sniffing.
	MCPSSE MCPTransport = "sse"
)

// MCPServerSpec is one structured MCP server definition: stdio carries
// Command/Args/Env; http (streamable) and sse (legacy) carry URL/Headers
// (plus the OAuth token from the secrets store when present).
type MCPServerSpec struct {
	Name      string
	Transport MCPTransport
	Command   string            // stdio
	Args      []string          // stdio
	Env       map[string]string // stdio
	URL       string            // http
	Headers   map[string]string // http
	// Optional marks the server skippable: a connect/initialize/listTools
	// failure logs a warning and drops that one server instead of failing
	// the build — a broken dependency must not block agent boot (issue #1
	// item 5). Validate errors stay hard failures either way: a malformed
	// spec is a config bug, not a flaky dependency.
	Optional bool
	// ConnectTimeout bounds this server's connect handshake (the era probe /
	// initialize handshake + tools/list). Zero means the assembly context's
	// deadline governs. It covers boot-time connection only, never tool calls
	// at turn time — a hanging remote server fails fast instead of stalling
	// every agent's assembly (issue #4).
	ConnectTimeout time.Duration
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
	case MCPHTTP, MCPSSE:
		if s.URL == "" {
			return fmt.Errorf("mcp spec %s: %s transport needs URL", s.Name, s.Transport)
		}
	default:
		return fmt.Errorf("mcp spec %s: unknown transport %q", s.Name, s.Transport)
	}
	return nil
}

// ConnectMCPStructured connects the structured specs — the same
// initialize/list/as-tools flow ConnectMCP runs, with the structured
// fields honored (args split, env via the sh -c prefix, headers on every
// request). Specs dial in parallel: boot cost is the slowest server's
// handshake, not the sum of all of them (issue #4). A spec marked
// Optional that fails to connect is skipped with a warning (the remaining
// servers stay); every other failure aborts and closes the clients that
// did connect.
func ConnectMCPStructured(ctx context.Context, log zerolog.Logger, specs []MCPServerSpec, st settings.Source, x executor.Executor) ([]coretools.Tool, []*mcp.Client, error) {
	// Validate every spec before dialing: a malformed spec is a config bug
	// and fails the build without a single connection attempt.
	for _, spec := range specs {
		if err := spec.Validate(); err != nil {
			return nil, nil, err
		}
	}
	type specResult struct {
		tools  []coretools.Tool
		client *mcp.Client
	}
	results := make([]specResult, len(specs))
	errs := make([]error, len(specs))
	var wg sync.WaitGroup
	for i := range specs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tools, client, err := connectMCPSpec(ctx, specs[i], st, x)
			results[i], errs[i] = specResult{tools: tools, client: client}, err
		}()
	}
	wg.Wait()
	// Assemble in spec order so the tool surface is deterministic
	// regardless of completion order.
	var out []coretools.Tool
	var clients []*mcp.Client
	for i, spec := range specs {
		if errs[i] != nil {
			if spec.Optional {
				log.Warn().Err(errs[i]).Str("name", spec.Name).Msg("optional MCP server skipped")
				if results[i].client != nil {
					_ = results[i].client.Close()
				}
				continue
			}
			// A hard failure must not leak the servers that did connect.
			for _, c := range clients {
				_ = c.Close()
			}
			return nil, nil, errs[i]
		}
		clients = append(clients, results[i].client)
		out = append(out, results[i].tools...)
		log.Info().Str("name", spec.Name).Str("transport", string(spec.Transport)).Int("tools", len(results[i].tools)).Msg("connected MCP server (structured)")
	}
	return out, clients, nil
}

// connectMCPSpec connects one spec to its client and tool surface; a
// non-nil client alongside an error is the caller's to close (the
// initialize succeeded and only the later exchange failed). The spec's
// ConnectTimeout, when set, bounds the whole handshake.
func connectMCPSpec(ctx context.Context, spec MCPServerSpec, st settings.Source, x executor.Executor) ([]coretools.Tool, *mcp.Client, error) {
	if spec.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.ConnectTimeout)
		defer cancel()
	}
	var client *mcp.Client
	if spec.Transport == MCPHTTP || spec.Transport == MCPSSE {
		var token func() string
		if st != nil {
			secret := mcp.McpTokenSecretPrefix + spec.Name + "_token"
			if st.HasSecret(secret) {
				token = func() string { return st.GetSecret(secret) }
			}
		}
		if spec.Transport == MCPSSE {
			client = mcp.NewSSEAuthHeaders(spec.Name, spec.URL, token, spec.Headers)
		} else {
			client = mcp.NewStreamableHTTPAuthHeaders(spec.Name, spec.URL, token, spec.Headers)
		}
	} else {
		client = mcp.NewStdioWithExecutor(x, spec.Name, "sh", "-c", mcp.CommandWithEnv(spec.Env, spec.Command, spec.Args))
	}
	if client == nil {
		return nil, nil, fmt.Errorf("mcp spec %s: failed to start", spec.Name)
	}
	if err := client.Initialize(ctx); err != nil {
		return nil, client, fmt.Errorf("mcp spec %s: initialize: %w", spec.Name, err)
	}
	list, err := client.ListTools(ctx)
	if err != nil {
		return nil, client, fmt.Errorf("mcp spec %s: tools/list: %w", spec.Name, err)
	}
	tools := append(client.AsTools(spec.Name, list), client.AsResourceTools(spec.Name)...)
	tools = append(tools, client.AsPromptTools(spec.Name)...)
	return tools, client, nil
}
