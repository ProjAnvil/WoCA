package config

import "testing"

func TestNormalizeInfersProviderFromModel(t *testing.T) {
	cases := []struct {
		model string
		want  Provider
	}{
		{"gpt-5", ProviderOpenAI},
		{"o3-mini", ProviderOpenAI},
		{"claude-sonnet-4-5", ProviderAnthropic},
		{"deepseek-v4-flash", ProviderAnthropic}, // not a wired inference: default posture
		{"", ProviderAnthropic},                  // nothing given at all
	}
	for _, tc := range cases {
		got, err := Config{Model: tc.model}.Normalize()
		if err != nil {
			t.Fatal(err)
		}
		if got.Provider != tc.want {
			t.Errorf("Normalize(model=%q).Provider = %q, want %q", tc.model, got.Provider, tc.want)
		}
	}
}

// Normalize must not pre-fill the recursion limit: agent.New owns the
// default (200) and the MaxTurns floor — a pinned number here would shadow
// both (the SWE-bench postmortem's regression vector).
func TestNormalizeLeavesRecursionToAgent(t *testing.T) {
	got, err := Config{Model: "claude-x"}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.RecursionLimit != 0 {
		t.Fatalf("Normalize pre-filled RecursionLimit = %d, want 0 (agent.New owns the default)", got.RecursionLimit)
	}
}

func TestNormalizeDefaultsModelPerProvider(t *testing.T) {
	got, err := Config{}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != ProviderAnthropic || got.Model != "claude-sonnet-4-5" {
		t.Fatalf("zero value = %s/%s, want anthropic/claude-sonnet-4-5", got.Provider, got.Model)
	}
	got, err = Config{Provider: ProviderOpenAI}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "gpt-4o" {
		t.Fatalf("openai default model = %s", got.Model)
	}
}

// Unknown providers fail FAST at construction with a clear error — never
// a silent route through the wrong partner (the Corpit v0.2.4 review's
// ollama/gemini concern: the semantics it asked to pin).
func TestBuildModelUnknownProviderErrors(t *testing.T) {
	for _, p := range []string{"ollama", "gemini", "groq", "bedrock"} {
		if _, err := BuildModel(Config{Provider: Provider(p), Model: "m"}); err == nil {
			t.Errorf("provider %q: want a construction error", p)
		}
	}
}
