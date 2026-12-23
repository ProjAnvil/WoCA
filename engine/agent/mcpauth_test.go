package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// Given an agent with the McpAuth flow wired (and a bare one without),
// When the McpAuth tool invokes with a server, an empty server, no field,
// and on the unwired agent,
// Then the wired agent registers the tool and authorizes the server, the
// empty value hits the tool's own guard while the field-less call fails
// schema validation earlier (langchain v0.16.0 validates required fields
// before the function runs), and the unwired agent omits the tool.
func TestMcpAuthTool(t *testing.T) {
	authorized := ""
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
		McpAuth: func(ctx context.Context, server string) error {
			authorized = server
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := a.toolByName["McpAuth"]
	if !ok {
		t.Fatal("McpAuth tool not registered when flow wired")
	}
	res, err := tool.Invoke(t.Context(), map[string]any{"server": "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if authorized != "acme" || !strings.Contains(res.Content, "Authorized MCP server acme") {
		t.Fatalf("result = %q authorized = %q", res.Content, authorized)
	}
	// An empty server value reaches the tool's own guard; a call without
	// the field is rejected earlier — langchain v0.16.0 Invoke validates
	// required schema fields before the function runs.
	res, _ = tool.Invoke(t.Context(), map[string]any{"server": ""})
	if !strings.Contains(res.Content, "Error") {
		t.Fatalf("missing server = %q", res.Content)
	}
	if _, err := tool.Invoke(t.Context(), map[string]any{}); err == nil {
		t.Fatal("field-less call must fail schema validation")
	}

	// Without wiring the tool is omitted.
	bare, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bare.toolByName["McpAuth"]; ok {
		t.Fatal("McpAuth should be omitted without a wired flow")
	}
}
