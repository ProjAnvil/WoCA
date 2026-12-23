package agent

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/tools"
)

// TestRecursionLimitDerivedFromMaxTurns: given unset, set, explicit-high,
// and explicit-low combinations of MaxTurns and RecursionLimit,
// When New compiles the agent,
// Then the MaxTurns round budget always outruns the compiled recursion
// limit — --max-turns is the authoritative cap (default 200; the floor
// lifts any explicit lower value while a higher explicit recursion wins).
// (SWE-bench postmortem: the old fixed 100-step default fired at 25 rounds
// while --max-turns 50 sat unused.)
func TestRecursionLimitDerivedFromMaxTurns(t *testing.T) {
	build := func(maxTurns, recursion int) *Agent {
		a, err := New(Config{
			Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
			Registry:       tools.NewRegistry(t.TempDir()),
			SystemPrompt:   "test",
			RecursionLimit: recursion,
			MaxTurns:       maxTurns,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		return a
	}

	if got := build(0, 0).recursionLimit; got != 200 {
		t.Fatalf("default recursion = %d, want 200 (50 rounds)", got)
	}
	if got := build(60, 0).recursionLimit; got != 60*SuperstepsPerRound+8 {
		t.Fatalf("max-turns 60 floor = %d, want %d", got, 60*SuperstepsPerRound+8)
	}
	if got := build(10, 500).recursionLimit; got != 500 {
		t.Fatalf("explicit recursion must win when above the floor: %d", got)
	}
	if got := build(300, 100).recursionLimit; got != 300*SuperstepsPerRound+8 {
		t.Fatalf("floor must lift an explicit lower recursion: %d", got)
	}
}
