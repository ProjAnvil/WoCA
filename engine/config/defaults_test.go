package config

import "testing"

// Given configs with only a model, only a provider, or neither — and one
// explicit provider/model pair, When Normalize runs, Then each incomplete
// config errors (no default provider, no model-name inference: empty fields
// are caller bugs, not defaults to fill) and the explicit pair is accepted.
func TestNormalizeRequiresExplicitProviderAndModel(t *testing.T) {
	if _, err := (Config{Model: "gpt-5"}).Normalize(); err == nil {
		t.Error("bare model name must not imply a provider")
	}
	if _, err := (Config{Provider: ProviderAnthropic}).Normalize(); err == nil {
		t.Error("provider without a model must error")
	}
	if _, err := (Config{}).Normalize(); err == nil {
		t.Error("empty config must error")
	}
	if _, err := (Config{Provider: ProviderOpenAI, Model: "gpt-5"}).Normalize(); err != nil {
		t.Fatalf("explicit pair rejected: %v", err)
	}
}

// Given a valid provider/model config with no recursion limit set,
// When Normalize runs, Then RecursionLimit stays 0 — agent.New owns the
// default (200) and the MaxTurns floor, and a pinned number here would
// shadow both (the SWE-bench postmortem's regression vector).
func TestNormalizeLeavesRecursionToAgent(t *testing.T) {
	got, err := (Config{Provider: ProviderAnthropic, Model: "claude-x"}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.RecursionLimit != 0 {
		t.Fatalf("Normalize pre-filled RecursionLimit = %d, want 0 (agent.New owns the default)", got.RecursionLimit)
	}
}

// Given the two supported providers, When ProviderDefaultModel is queried,
// Then anthropic maps to claude-sonnet-4-5 and openai to gpt-4o — the
// presets carry the canned pairs; the CLI posture fills its own flag
// defaults through this lookup.
func TestPresetModelPairs(t *testing.T) {
	if got := ProviderDefaultModel(ProviderAnthropic); got != "claude-sonnet-4-5" {
		t.Fatalf("anthropic preset model = %s", got)
	}
	if got := ProviderDefaultModel(ProviderOpenAI); got != "gpt-4o" {
		t.Fatalf("openai preset model = %s", got)
	}
}

// Given configs naming unsupported providers (ollama, gemini, groq,
// bedrock), When BuildModel runs, Then each fails fast at construction with
// a clear error — never a silent route through the wrong partner (the
// Corpit v0.2.4 review's ollama/gemini concern: the semantics it asked to
// pin).
func TestBuildModelUnknownProviderErrors(t *testing.T) {
	for _, p := range []string{"ollama", "gemini", "groq", "bedrock"} {
		if _, err := BuildModel(Config{Provider: Provider(p), Model: "m"}); err == nil {
			t.Errorf("provider %q: want a construction error", p)
		}
	}
}
