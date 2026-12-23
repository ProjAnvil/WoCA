package config

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// captureAnthropic spins up a fake Anthropic endpoint returning a canned
// message and records request bodies.
func captureAnthropic(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{
			"id":"msg_t","type":"message","role":"assistant","model":"claude-test",
			"stop_reason":"end_turn",
			"content":[{"type":"text","text":"ok"}],
			"usage":{"input_tokens":1,"output_tokens":1}
		}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func invokeOnce(t *testing.T, cfg Config) *[]map[string]any {
	t.Helper()
	srv, bodies := captureAnthropic(t)
	cfg.BaseURL = srv.URL
	cfg.APIKey = "test-key"
	m, err := BuildModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Invoke(t.Context(), []messages.Message{messages.Human("hi")}); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	return bodies
}

// Given an anthropic config with ThinkingBudget 2048, When the built model
// invokes against a captured endpoint, Then the request body carries
// thinking enabled with budget_tokens 2048 alongside max_tokens 8192.
func TestBuildModelSendsThinkingBudget(t *testing.T) {
	bodies := invokeOnce(t, Config{Provider: ProviderAnthropic, Model: "claude-test", ThinkingBudget: 2048, MaxTokens: 8192})
	if len(*bodies) != 1 {
		t.Fatalf("requests = %d", len(*bodies))
	}
	body := (*bodies)[0]
	thinking, _ := body["thinking"].(map[string]any)
	if thinking == nil || thinking["type"] != "enabled" || thinking["budget_tokens"].(float64) != 2048 {
		t.Fatalf("thinking field = %v", body["thinking"])
	}
	if body["max_tokens"].(float64) != 8192 {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
}

// Given a thinking budget at or above MaxTokens (an invalid pairing for
// the API), When BuildModel invokes, Then the wire max_tokens is raised to
// budget + ThinkingOutputHeadroom (the escalation-path linkage).
func TestBuildModelThinkingRaisesTightCap(t *testing.T) {
	// An output cap at or below the budget is invalid for the API; BuildModel
	// must raise it (the escalation-path linkage).
	bodies := invokeOnce(t, Config{Provider: ProviderAnthropic, Model: "claude-test", ThinkingBudget: 4096, MaxTokens: 4000})
	if got := (*bodies)[0]["max_tokens"].(float64); int(got) != 4096+ThinkingOutputHeadroom {
		t.Fatalf("max_tokens = %v, want %d", got, 4096+ThinkingOutputHeadroom)
	}
}

// Given an anthropic config with no thinking budget, When the built model
// invokes, Then the request body carries no thinking field at all.
func TestBuildModelNoThinkingByDefault(t *testing.T) {
	bodies := invokeOnce(t, Config{Provider: ProviderAnthropic, Model: "claude-test", MaxTokens: 1000})
	if _, present := (*bodies)[0]["thinking"]; present {
		t.Fatal("thinking must be absent without a budget")
	}
}

// Given configs with a sub-minimum budget, a 20000 budget, and a 2048
// budget under an ample cap, When Normalize runs, Then budgets clamp to
// MinThinkingBudget, MaxTokens becomes budget + headroom when the cap is
// tight, and an ample cap is left unchanged.
func TestNormalizeThinkingBudget(t *testing.T) {
	n, err := Config{Provider: ProviderAnthropic, Model: "claude-x", ThinkingBudget: 100, MaxTokens: 8192}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if n.ThinkingBudget != MinThinkingBudget {
		t.Fatalf("budget = %d, want clamp to %d", n.ThinkingBudget, MinThinkingBudget)
	}
	n, _ = Config{Provider: ProviderAnthropic, Model: "claude-x", ThinkingBudget: 20000, MaxTokens: 8192}.Normalize()
	if n.MaxTokens != 20000+ThinkingOutputHeadroom {
		t.Fatalf("max_tokens = %d, want budget + headroom", n.MaxTokens)
	}
	n, _ = Config{Provider: ProviderAnthropic, Model: "claude-x", ThinkingBudget: 2048, MaxTokens: 16384}.Normalize()
	if n.MaxTokens != 16384 {
		t.Fatalf("ample cap should not change: %d", n.MaxTokens)
	}
}

// Given an openai config with a thinking budget (the partner has no
// thinking knob), When BuildModel runs, Then construction still succeeds.
func TestBuildModelOpenAIIgnoresThinking(t *testing.T) {
	// The openai partner has no thinking knob: building must still succeed.
	m, err := BuildModel(Config{Provider: ProviderOpenAI, Model: "gpt-4o", ThinkingBudget: 4096})
	if err != nil || m == nil {
		t.Fatalf("openai build: %v %v", m, err)
	}
}

// Given a 60000 budget under a 64000 cap (the recovery path rebuilds at
// the escalated cap with thinking on), When the model invokes, Then the
// request carries max_tokens 64000 with the budget clamped to
// MaxThinkingBudget, which the cap comfortably exceeds.
func TestEscalatedCapKeepsThinking(t *testing.T) {
	// The recovery path rebuilds at the escalated cap with thinking on; the
	// budget clamps to MaxThinkingBudget, which the 64k cap comfortably
	// exceeds, and the request carries both.
	bodies := invokeOnce(t, Config{Provider: ProviderAnthropic, Model: "claude-test", ThinkingBudget: 60000, MaxTokens: 64000})
	body := (*bodies)[0]
	if got := body["max_tokens"].(float64); int(got) != 64000 {
		t.Fatalf("escalated max_tokens = %v", got)
	}
	thinking, _ := body["thinking"].(map[string]any)
	if thinking == nil || int(thinking["budget_tokens"].(float64)) != MaxThinkingBudget {
		t.Fatalf("thinking = %v", thinking)
	}
}

// Given the thinking level ladder, its budget-to-level inverse, the
// per-provider/model level tables, the claude-3 name patterns, and the
// provider support notes, When ThinkingBudgetFor, ThinkingLevel,
// ThinkingLevelsFor, isClaude3, and ThinkingSupportNote run over positive
// and negative cases, Then off/low/medium/high map to their canonical
// budgets and back, unknown levels fail, level tables match each family
// (nil or empty where unsupported), claude-3 names are detected, and only
// openai carries a reasoning_effort note.
func TestThinkingLadder(t *testing.T) {
	for _, c := range []struct {
		level  string
		budget int
		ok     bool
	}{
		{ThinkingLevelOff, 0, true},
		{ThinkingLevelLow, ThinkingBudgetLow, true},
		{ThinkingLevelMedium, ThinkingBudgetMedium, true},
		{ThinkingLevelHigh, ThinkingBudgetHigh, true},
		{"mega", 0, false},
	} {
		b, ok := ThinkingBudgetFor(c.level)
		if ok != c.ok || (c.ok && b != c.budget) {
			t.Errorf("ThinkingBudgetFor(%q) = %d %v", c.level, b, ok)
		}
	}
	for _, c := range []struct {
		budget int
		want   string
	}{
		{0, ThinkingLevelOff},
		{-5, ThinkingLevelOff},
		{1024, ThinkingLevelLow},
		{ThinkingBudgetMedium, ThinkingLevelMedium},
		{ThinkingBudgetHigh, ThinkingLevelHigh},
		{99999, ThinkingLevelHigh},
	} {
		if got := ThinkingLevel(c.budget); got != c.want {
			t.Errorf("ThinkingLevel(%d) = %q", c.budget, got)
		}
	}
	// Levels per provider/model pattern.
	if got := ThinkingLevelsFor(ProviderAnthropic, ""); got != nil {
		t.Errorf("empty model = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderAnthropic, "claude-sonnet-4-5"); len(got) != 3 {
		t.Errorf("sonnet levels = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderAnthropic, "claude-3-5-sonnet"); got != nil {
		t.Errorf("claude3 levels = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderOpenAI, "gpt-4o"); got != nil {
		t.Errorf("gpt-4o levels = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderOpenAI, "o3"); len(got) == 0 {
		t.Errorf("o3 levels = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderAnthropic, "glm-4.6"); len(got) == 0 {
		t.Errorf("glm levels = %v", got)
	}
	if got := ThinkingLevelsFor(ProviderOpenAI, "deepseek-chat"); len(got) == 0 {
		t.Errorf("deepseek levels = %v", got)
	}
	for _, m := range []string{"claude-3-opus", "claude-opus-3", "claude-sonnet-3", "claude-haiku-3"} {
		if !isClaude3(m) {
			t.Errorf("isClaude3(%q) = false", m)
		}
	}
	if isClaude3("claude-sonnet-4-5") {
		t.Error("4.5 is not claude3")
	}
	for _, c := range []struct {
		p    Provider
		want string
	}{
		{ProviderOpenAI, "OpenAI reasoning_effort"},
		{ProviderAnthropic, ""},
	} {
		note := ThinkingSupportNote(c.p)
		if (c.want == "" && note != "") || (c.want != "" && len(note) < len(c.want)) {
			t.Errorf("note %v = %q", c.p, note)
		}
	}
}

// Adaptive-thinking families (fork modelprofiles: claude-opus-5*,
// claude-fable-5*, claude-sonnet-5-5*) reject manual thinking configs and
// take effort via output_config instead; fable-5/sonnet-5-5 also reject
// non-default sampling. BuildModel must map the thinking level onto
// WithEffort for them and fail fast on a configured temperature.

// Given an adaptive-thinking family model with a medium thinking level,
// When the built model invokes, Then the request maps the level onto
// output_config.effort and carries no manually enabled thinking budget.
func TestBuildModelAdaptiveFamilySendsEffortNotBudget(t *testing.T) {
	bodies := invokeOnce(t, Config{
		Provider: ProviderAnthropic, Model: "claude-sonnet-5-5-20261001",
		ThinkingBudget: ThinkingBudgetMedium, MaxTokens: 8192,
	})
	body := (*bodies)[0]
	oc, _ := body["output_config"].(map[string]any)
	if oc == nil || oc["effort"] != ThinkingLevelMedium {
		t.Fatalf("output_config = %v, want effort %q", body["output_config"], ThinkingLevelMedium)
	}
	if thinking, _ := body["thinking"].(map[string]any); thinking != nil {
		if thinking["type"] == "enabled" || thinking["budget_tokens"] != nil {
			t.Fatalf("thinking = %v, want no manual budget on an adaptive-thinking model", thinking)
		}
	}
}

// Given an adaptive-thinking family model with no thinking level,
// When the built model invokes, Then the request carries neither
// output_config nor an enabled thinking field.
func TestBuildModelAdaptiveFamilyNoBudgetSendsNeither(t *testing.T) {
	bodies := invokeOnce(t, Config{
		Provider: ProviderAnthropic, Model: "claude-opus-5-20260929",
		MaxTokens: 8192,
	})
	body := (*bodies)[0]
	if _, present := body["output_config"]; present {
		t.Fatalf("output_config = %v, want absent without a thinking level", body["output_config"])
	}
	if thinking, _ := body["thinking"].(map[string]any); thinking != nil && thinking["type"] == "enabled" {
		t.Fatalf("thinking = %v, want no manual thinking without a level", thinking)
	}
}

// Given a sampling-rejecting adaptive model built with a temperature,
// When BuildModel runs, Then construction fails fast rather than sending
// non-default sampling to the API.
func TestBuildModelAdaptiveFamilyRejectsTemperature(t *testing.T) {
	_, err := BuildModel(Config{
		Provider: ProviderAnthropic, Model: "claude-fable-5-20261015",
		Temperature: 0.7, MaxTokens: 8192,
	})
	if err == nil {
		t.Fatal("BuildModel accepted a temperature on a sampling-rejecting adaptive model")
	}
}

// Given a thinking-capable non-adaptive claude (sonnet-4-5) with a 2048
// budget, When the built model invokes, Then the request keeps the legacy
// schema: thinking enabled with budget_tokens 2048.
func TestBuildModelLegacyClaudeKeepsBudget(t *testing.T) {
	// A thinking-capable non-adaptive claude keeps the budget_tokens schema.
	bodies := invokeOnce(t, Config{
		Provider: ProviderAnthropic, Model: "claude-sonnet-4-5",
		ThinkingBudget: 2048, MaxTokens: 8192,
	})
	thinking, _ := (*bodies)[0]["thinking"].(map[string]any)
	if thinking == nil || thinking["type"] != "enabled" || thinking["budget_tokens"].(float64) != 2048 {
		t.Fatalf("thinking = %v, want enabled budget 2048", thinking)
	}
}
