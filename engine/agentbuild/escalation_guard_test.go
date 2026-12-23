package agentbuild

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/rs/zerolog"
)

func fakeStaticModel() language.ChatModel {
	return language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
}

// Given a host-owned ChatModel (which cannot be rebuilt from provider
// strings), When the agent is built and BeginOutputEscalation runs,
// Then the escalator stays unwired — swapping in the DefaultAnthropic
// posture on truncation would change vendors mid-run.
func TestEscalatorUnwiredForHostChatModel(t *testing.T) {
	ap, err := BuildAgent(t.Context(), Options{
		Workdir:   t.TempDir(),
		ChatModel: fakeStaticModel(),
	}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer ap.PluginMgr.Close()
	defer ap.Agent.Close()
	if _, ok := ap.Agent.BeginOutputEscalation(); ok {
		t.Fatal("escalator engaged for a host-owned ChatModel")
	}
}

// Given an unknown provider with a fallback model, When BuildAgent
// assembles, Then it fails at assembly through the same provider
// validation — not mid-run on the retry router.
func TestFallbackUnknownProviderFailsAtAssembly(t *testing.T) {
	_, err := BuildAgent(t.Context(), Options{
		Workdir:       t.TempDir(),
		Provider:      "ollama",
		Model:         "llama3",
		FallbackModel: "llama3:8b",
	}, zerolog.Nop())
	if err == nil || !strings.Contains(err.Error(), "unknown provider") {
		t.Fatalf("want an assembly-time unknown-provider error, got %v", err)
	}
}
