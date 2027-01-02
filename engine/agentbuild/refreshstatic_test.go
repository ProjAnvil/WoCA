package agentbuild

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"github.com/projanvil/langchain-golang/core/language"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/tools"
)

// probeExtra is a static host tool standing in for the app-level extras
// (the scheduled slot, the workflow plane's WorkflowRun).
func probeExtra() coretools.Tool {
	t, err := coretools.FromFunc("ProbeExtra", "probe tool", func(_ context.Context, _ struct{}) (coretools.Result, error) {
		return coretools.Result{Content: "ok"}, nil
	})
	return tools.MustTool(t, err)
}

// Given an agent built with a static host extra, When the between-turn
// refresh runs (RefreshToolsNow), Then the static extra survives — the
// refresh re-collects the dynamic extras (MCP, plugins) and must not evict
// the host tools that joined through ExtraTools.
func TestRefreshKeepsStaticExtraTools(t *testing.T) {
	workdir := t.TempDir()
	ap, err := BuildAgent(context.Background(), Options{
		ChatModel:    language.NewFakeChatModel(),
		ToolRegistry: tools.NewRegistry(workdir),
		Prompt:       "t",
		Workdir:      workdir,
		ExtraTools:   []coretools.Tool{probeExtra()},
	}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	a := ap.Agent
	if !hasTool(a, "ProbeExtra") {
		t.Fatal("static extra missing at build")
	}
	a.RefreshToolsNow(context.Background())
	if !hasTool(a, "ProbeExtra") {
		t.Fatal("static extra evicted by the between-turn refresh")
	}
}

func hasTool(a *agent.Agent, name string) bool {
	for _, n := range a.ToolNames() {
		if n == name {
			return true
		}
	}
	return false
}
