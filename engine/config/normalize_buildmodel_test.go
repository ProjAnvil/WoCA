package config

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
)

// Given a config with an unknown provider, When Normalize runs and
// BuildModel is attempted with the same provider, Then Normalize passes
// the provider and model through unchanged (a host-injected ChatModel
// makes the string informational) while BuildModel rejects it.
func TestNormalizeUnknownProvider(t *testing.T) {
	// Normalize passes unknown providers through (a host-injected ChatModel
	// makes the string informational); BuildModel, the consumer, rejects.
	n, err := (Config{Provider: Provider("weird"), Model: "m"}).Normalize()
	if err != nil {
		t.Fatalf("Normalize rejected an unknown provider: %v", err)
	}
	if n.Provider != Provider("weird") || n.Model != "m" {
		t.Fatalf("provider/model not preserved: %+v", n)
	}
	if _, err := BuildModel(Config{Provider: Provider("weird")}); err == nil {
		t.Fatal("BuildModel accepted an unknown provider")
	}
}

// Given a minimal openai config with no optional fields, When Normalize
// fills the defaults, Then MaxTokens becomes 8192 and the provider, model,
// default permission mode, unset recursion limit, and "." work dir are
// preserved.
func TestNormalizeDefaultMaxTokens(t *testing.T) {
	n, err := (Config{Provider: ProviderOpenAI, Model: "gpt-4o"}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if n.MaxTokens != 8192 {
		t.Fatalf("MaxTokens = %d, want default 8192", n.MaxTokens)
	}
	if n.Provider != ProviderOpenAI || n.Model != "gpt-4o" || n.PermissionMode != ModeDefault ||
		n.RecursionLimit != 0 || n.WorkDir != "." {
		t.Fatalf("defaults not filled: %+v", n)
	}
}

// Given an anthropic config whose thinking budget exceeds the maximum,
// When Normalize runs, Then the budget clamps to MaxThinkingBudget and
// MaxTokens is raised to budget + ThinkingOutputHeadroom.
func TestNormalizeClampsHighThinkingBudget(t *testing.T) {
	n, err := Config{Provider: ProviderAnthropic, Model: "claude-x", ThinkingBudget: 500000, MaxTokens: 8192}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if n.ThinkingBudget != MaxThinkingBudget {
		t.Fatalf("budget = %d, want clamp to %d", n.ThinkingBudget, MaxThinkingBudget)
	}
	if n.MaxTokens != MaxThinkingBudget+ThinkingOutputHeadroom {
		t.Fatalf("MaxTokens = %d, want budget+headroom", n.MaxTokens)
	}
}

// Given provider/model pairs outside any adaptive-thinking family — a
// non-claude model behind anthropic, a vendor model keyed by name, and a
// claude behind an unknown provider, When ThinkingLevelsFor is consulted,
// Then every negative pattern reports nil.
func TestThinkingLevelsForNegativePatterns(t *testing.T) {
	if got := ThinkingLevelsFor(ProviderAnthropic, "gpt-4o"); got != nil {
		t.Errorf("anthropic non-claude = %v", got)
	}
	// Vendor models key on the model name behind the standard providers.
	if got := ThinkingLevelsFor(ProviderAnthropic, "glm-4"); got != nil {
		t.Errorf("glm-4 = %v", got)
	}
	if got := ThinkingLevelsFor(Provider("nope"), "claude-sonnet-4-5"); got != nil {
		t.Errorf("unknown provider = %v", got)
	}
}

// Given an openai config with a temperature set, When BuildModel runs,
// Then construction succeeds.
func TestBuildModelTemperatureOption(t *testing.T) {
	m, err := BuildModel(Config{Provider: ProviderOpenAI, Model: "gpt-4o", Temperature: 0.7})
	if err != nil || m == nil {
		t.Fatalf("build with temperature: %v %v", m, err)
	}
}

// Given an anthropic config with a sub-minimum thinking budget, When the
// built model invokes against a captured endpoint, Then the wire request's
// budget_tokens is clamped to MinThinkingBudget before it reaches the API.
func TestBuildModelThinkingBudgetClamp(t *testing.T) {
	// A sub-minimum budget is clamped before it reaches the wire.
	bodies := invokeOnce(t, Config{Provider: ProviderAnthropic, Model: "claude-test", ThinkingBudget: 10, MaxTokens: 9000})
	thinking, _ := (*bodies)[0]["thinking"].(map[string]any)
	if thinking == nil || int(thinking["budget_tokens"].(float64)) != MinThinkingBudget {
		t.Fatalf("clamped thinking = %v, want budget %d", thinking, MinThinkingBudget)
	}
}

// Given the default environment and then WOCA_KEEPALIVE_MODELS=1,
// When modelHTTPClient builds a client, Then keep-alives are disabled by
// default (a non-nil client) and the env override opts back into the
// shared keep-alive client (nil).
func TestModelHTTPClientKeepaliveEnv(t *testing.T) {
	if c := modelHTTPClient(); c == nil {
		t.Fatal("default client must disable keep-alives, not be nil")
	}
	t.Setenv("WOCA_KEEPALIVE_MODELS", "1")
	if c := modelHTTPClient(); c != nil {
		t.Fatalf("keepalive env override = %+v, want nil", c)
	}
}

// Given a namedModel that already carries a name, When withName is called
// with a replacement, Then the model is still a namedModel reporting the
// original name — never rewrapped.
func TestWithNamePassthrough(t *testing.T) {
	inner := namedModel{ChatModel: language.NewFakeChatModel(), name: "original"}
	got := withName(inner, "replacement")
	nm, ok := got.(namedModel)
	if !ok {
		t.Fatalf("withName = %T, want namedModel", got)
	}
	if nm.name != "original" {
		t.Fatalf("withName rewrapped a model that already has a name: %q", nm.name)
	}
	if nm.Name() != "original" {
		t.Fatalf("Name() = %q, want original", nm.Name())
	}
}
