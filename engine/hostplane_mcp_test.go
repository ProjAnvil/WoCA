// Optional MCP server specs (issue #1 item 5, spec §6.2): a broken
// optional server is skipped at build — the engine boots and the turn
// runs; a required one still fails engine.New.
package engine

import (
	"context"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/agentbuild"
)

func TestOptionalMCPServerDoesNotBlockBoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMCPServerSpecs(agentbuild.MCPServerSpec{
			Name: "bad", Transport: agentbuild.MCPStdio, Command: "exit 1", Optional: true,
		}),
	)
	if err != nil {
		t.Fatalf("an optional broken server must not block boot: %v", err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "hi")
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	if len(requests()) == 0 {
		t.Fatal("no provider request captured")
	}
}

func TestRequiredMCPServerFailureFailsNew(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv, _ := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithMCPServerSpecs(agentbuild.MCPServerSpec{
			Name: "bad", Transport: agentbuild.MCPStdio, Command: "exit 1",
		}),
	)
	if err == nil {
		t.Fatal("a required broken server must fail engine.New")
	}
}
