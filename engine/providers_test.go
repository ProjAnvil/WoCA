package engine

import "testing"

// The root-package provider vocabulary re-exports engine/config (issue
// WoCA#6): hosts derive capabilities and validate stored configs from
// these instead of hardcoding strings that go stale.
func TestProviderReExports(t *testing.T) {
	got := Providers()
	want := []string{"anthropic", "openai"}
	if len(got) != len(want) {
		t.Fatalf("Providers() = %v, want %v", got, want)
	}
	for i, p := range got {
		if string(p) != want[i] {
			t.Fatalf("Providers()[%d] = %q, want %q", i, p, want[i])
		}
	}
	if string(ProviderAnthropic) != "anthropic" || string(ProviderOpenAI) != "openai" {
		t.Fatalf("constants = %q / %q", ProviderAnthropic, ProviderOpenAI)
	}
	for _, ok := range []string{"anthropic", "openai"} {
		if err := ValidProvider(ok); err != nil {
			t.Fatalf("ValidProvider(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"glm", "deepseek", "", "anthropic "} {
		if err := ValidProvider(bad); err == nil {
			t.Fatalf("ValidProvider(%q) = nil, want refusal", bad)
		}
	}
}
