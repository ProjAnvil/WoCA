package config

import (
	"testing"
)

// Given the provider registry, When Providers, ProviderDefaultBaseURL,
// ProviderDefaultModel, and Default are queried, Then exactly two providers
// exist, each defaults to an empty base URL with its canned model, and the
// package default is anthropic / claude-sonnet-4-5 at 8192 max tokens.
func TestProvidersAndDefaults(t *testing.T) {
	if got := Providers(); len(got) != 2 {
		t.Fatalf("Providers = %v", got)
	}
	for _, c := range []struct {
		p     Provider
		url   string
		model string
	}{
		{ProviderOpenAI, "", "gpt-4o"},
		{ProviderAnthropic, "", "claude-sonnet-4-5"},
	} {
		if got := ProviderDefaultBaseURL(c.p); got != c.url {
			t.Errorf("base URL %v = %q", c.p, got)
		}
		if got := ProviderDefaultModel(c.p); got != c.model {
			t.Errorf("model %v = %q", c.p, got)
		}
	}
	def := Default()
	if def.Provider != ProviderAnthropic || def.Model != "claude-sonnet-4-5" || def.MaxTokens != 8192 {
		t.Fatalf("Default = %+v", def)
	}
}
