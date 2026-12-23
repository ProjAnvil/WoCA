package agent

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// TestUsageAccumulatesAcrossCalls verifies the /cost backing store: given
// two calls whose responses carry usage (the first with cache details),
// When Usage and LastUsage read after both,
// Then every call folds its UsageMetadata into session totals (requests,
// token sums, cache read/write kept), and LastUsage mirrors the most recent
// call only (the context display's exact counterpart of the estimated
// breakdown).
func TestUsageAccumulatesAcrossCalls(t *testing.T) {
	resp1 := messages.AI("first")
	resp1.UsageMetadata = messages.UsageMetadata{
		InputTokens: 100, OutputTokens: 20, TotalTokens: 120,
		InputTokenDetails: &messages.InputTokenDetails{CacheRead: 50, CacheCreation: 10},
	}
	resp2 := messages.AI("second")
	resp2.UsageMetadata = messages.UsageMetadata{InputTokens: 30, OutputTokens: 5, TotalTokens: 35}
	model := language.NewFakeChatModel(language.WithResponses(resp1, resp2))
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("a")}, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("b")}, "t"); err != nil {
		t.Fatal(err)
	}
	u := a.Usage()
	if u.Requests != 2 || u.InputTokens != 130 || u.OutputTokens != 25 || u.TotalTokens != 155 {
		t.Fatalf("totals = %+v", u)
	}
	if u.CacheReadTokens != 50 || u.CacheWriteTokens != 10 {
		t.Fatalf("cache detail lost: %+v", u)
	}
	// LastUsage mirrors the most recent call only (the context display's
	// exact counterpart of the estimated breakdown).
	if lu := a.LastUsage(); lu.InputTokens != 30 || lu.OutputTokens != 5 || lu.CacheReadTokens != 0 || lu.CacheWriteTokens != 0 {
		t.Fatalf("last = %+v, want the second call only", lu)
	}
}

// TestUsageZeroWhenProviderOmits: given a response carrying no usage
// metadata,
// When Usage reads after the call,
// Then the zero-usage response is not counted as a request.
func TestUsageZeroWhenProviderOmits(t *testing.T) {
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("no usage reported")))
	a, err := New(Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t"); err != nil {
		t.Fatal(err)
	}
	if u := a.Usage(); u.Requests != 0 {
		t.Fatalf("zero-usage response counted: %+v", u)
	}
}
