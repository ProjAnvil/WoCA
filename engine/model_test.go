package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine"
)

// TestQueryWithChatModel pins the host-model seam: WithChatModel supplies
// the agent's model verbatim, so a scripted fake answers the turn without
// any provider configuration.
func TestQueryWithChatModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	fake := language.NewFakeChatModel(language.WithResponses(messages.AI("from the host model")))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	s, err := engine.Query(ctx, "say hi",
		engine.WithDB("none"),
		engine.WithWorkdir(t.TempDir()),
		engine.WithChatModel(fake),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var res *engine.Result
	for ev := range s.Events() {
		if ev.Type == engine.EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	if res.IsError {
		t.Fatalf("run errored: %s", res.ErrorText)
	}
	if res.Text != "from the host model" {
		t.Fatalf("result text = %q, want the host model's reply", res.Text)
	}
}
