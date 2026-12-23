// Finish-signal pinning and the models.dev-driven adaptive-family detection
// (fork v0.17.0).
package config

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
)

// Given model names with and without a trailing 8-digit date (including
// non-digit tails, 9-digit tails, bare dates, and empty input),
// When stripDateSuffix runs, Then exactly the true dated snapshots lose
// their suffix and a strip that would empty the name is skipped.
func TestStripDateSuffix(t *testing.T) {
	cases := map[string]string{
		"claude-opus-5-20260205":     "claude-opus-5",
		"claude-sonnet-4-5-20250514": "claude-sonnet-4-5",
		"claude-3-7-sonnet-20250219": "claude-3-7-sonnet",
		"claude-opus-5":              "claude-opus-5",
		"claude-opus-5-2026020x":     "claude-opus-5-2026020x",  // not all digits
		"claude-opus-5-202602055":    "claude-opus-5-202602055", // 9-digit tail
		"gpt-4o":                     "gpt-4o",
		"":                           "",
		"20260205":                   "20260205",
		"-20260205":                  "-20260205", // strip would empty the name
	}
	for in, want := range cases {
		if got := stripDateSuffix(in); got != want {
			t.Errorf("stripDateSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}

// Given claude model names — adaptive-family registry hits, dated
// snapshots, prefix-table fallback aliases, budget-family claude models,
// and non-claude names, When isAdaptiveThinkingModel classifies each,
// Then adaptive families report true (via the models.dev profile or the
// prefix table on a registry miss) and the rest report false.
func TestIsAdaptiveThinkingModel(t *testing.T) {
	cases := map[string]bool{
		// models.dev registry hits (profile declares reasoning_effort_levels).
		"claude-opus-5":          true,
		"claude-opus-5-20260205": true, // dated snapshot → base-family lookup
		"claude-sonnet-5-5":      true,
		"claude-fable-5":         true,
		"claude-sonnet-4-5":      false, // budget family: profile has no effort levels
		"claude-3-7-sonnet":      false,
		// Registry misses fall back to the prefix table.
		"claude-opus-5-gateway-alias": true,
		"claude-fable-5-preview":      true,
		"gpt-4o":                      false,
		"some-other-model":            false,
	}
	for model, want := range cases {
		if got := isAdaptiveThinkingModel(model); got != want {
			t.Errorf("isAdaptiveThinkingModel(%q) = %v, want %v", model, got, want)
		}
	}
}

// Given a config for each provider branch (anthropic claude-sonnet-4-5,
// openai gpt-4o), When BuildModel constructs the model — unwrapping any
// wrapper to reach the capability interface — Then each built model
// reports RequiresFinishSignal() == true: the shared HTTP client would
// otherwise opt every model out of the fork's own-API default.
func TestBuildModelRequiresFinishSignal(t *testing.T) {
	type checker interface{ RequiresFinishSignal() bool }
	for _, tc := range []struct {
		provider Provider
		model    string
	}{
		{ProviderAnthropic, "claude-sonnet-4-5"},
		{ProviderOpenAI, "gpt-4o"},
	} {
		m, err := BuildModel(Config{Provider: tc.provider, Model: tc.model, APIKey: "k"})
		if err != nil {
			t.Fatalf("%s: %v", tc.model, err)
		}
		if u, ok := m.(interface{ Unwrap() language.ChatModel }); ok {
			m = u.Unwrap() // capability interfaces live on the wrapped model
		}
		c, ok := m.(checker)
		if !ok {
			t.Fatalf("%s: model does not implement FinishSignalChecker", tc.model)
		}
		if !c.RequiresFinishSignal() {
			t.Fatalf("%s: RequiresFinishSignal() = false, want true", tc.model)
		}
	}
}
