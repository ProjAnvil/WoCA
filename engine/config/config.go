// Package config holds the user-facing configuration for the woca harness:
// provider/model selection, credentials, permission policy, and working
// directory.

package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/modelconfig"
	"github.com/projanvil/langchain-golang/modelprofiles"
	"github.com/projanvil/langchain-golang/partners/anthropic"
	"github.com/projanvil/langchain-golang/partners/openai"
)

// Provider identifies a model provider backend.
type Provider string

const (
	ProviderAnthropic Provider = "anthropic"
	ProviderOpenAI    Provider = "openai"
)

// Vendor gateways (GLM, DeepSeek, ...) are deliberately NOT providers of
// their own: both expose the Anthropic Messages and OpenAI
// Chat Completions standards, so a user reaches them with the standard
// provider plus --base-url (e.g. anthropic + open.bigmodel.cn/api/anthropic,
// openai + api.deepseek.com/v1). Model-name capabilities (context window,
// thinking levels) key on the MODEL prefix below, whatever the gateway.

// Providers lists the settable provider names.
func Providers() []Provider {
	return []Provider{ProviderAnthropic, ProviderOpenAI}
}

// ValidProvider reports whether name is a provider BuildModel accepts,
// returning the same error BuildModel would (the single refusal point,
// config.go's BuildModel switch). Hosts validating stored configuration
// or advertised capabilities call this instead of importing the switch;
// the informational-provider contract (a host-injected ChatModel may
// carry any label) is unaffected.
func ValidProvider(name string) error {
	switch Provider(name) {
	case ProviderAnthropic, ProviderOpenAI:
		return nil
	}
	return fmt.Errorf("config: unknown provider %q", name)
}

// ProviderDefaultBaseURL is the API base a provider uses when the user has
// not configured one ("" = the adapter's own default).
func ProviderDefaultBaseURL(p Provider) string {
	switch p {
	default:
		return ""
	}
}

// ProviderDefaultModel is the model the built-in presets carry and the
// CLI layer falls back to when its flags are empty — the engine API
// itself requires an explicit model (Normalize errors on empty).
func ProviderDefaultModel(p Provider) string {
	switch p {
	case ProviderOpenAI:
		return "gpt-4o"
	default:
		return "claude-sonnet-4-5"
	}
}

// ContextWindowFor returns the model's context-window limit in input tokens
// (0 = unknown; the UI then hides the percentage bar). It matches on the
// model name rather than the provider field — gateways commonly run one
// vendor's models behind another's API (deepseek-* on an OpenAI-compatible
// base URL), so the name is the reliable signal. Public vendor limits with
// conservative prefix matching; an unknown model reports 0 rather than a
// guess, since a wrong limit is worse than none for the usage display.
func ContextWindowFor(model string) int {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return 0
	}
	switch {
	case strings.HasPrefix(m, "claude"):
		return 200_000
	case strings.HasPrefix(m, "glm-4.5"):
		return 128_000
	case strings.HasPrefix(m, "glm-4.6"), strings.HasPrefix(m, "glm-4.7"), strings.HasPrefix(m, "glm-5"):
		return 200_000
	case strings.HasPrefix(m, "deepseek"):
		return 128_000
	case strings.HasPrefix(m, "gpt-5"):
		return 400_000
	case strings.HasPrefix(m, "gpt-4.1"):
		return 1_000_000
	case strings.HasPrefix(m, "gpt-4o"), strings.HasPrefix(m, "gpt-4-turbo"):
		return 128_000
	case strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
		return 200_000
	}
	return 0
}

// PermissionMode controls how tool calls are authorized.
type PermissionMode string

const (
	// ModeDefault asks for confirmation before write/shell tools.
	ModeDefault PermissionMode = "default"
	// ModeAcceptEdits auto-accepts file edits (Write/Edit) but still asks
	// before shell commands.
	ModeAcceptEdits PermissionMode = "acceptEdits"
	// ModeBypass allows every tool without prompting.
	ModeBypass PermissionMode = "bypassPermissions"
	// ModeReadOnly denies write/shell tools entirely.
	ModeReadOnly PermissionMode = "readOnly"
	// ModePlan is read-only plus a planning hint.
	ModePlan PermissionMode = "plan"
)

// Config is the complete harness configuration.
type Config struct {
	Provider       Provider
	Model          string
	APIKey         string
	BaseURL        string
	MaxTokens      int
	Temperature    float64
	PermissionMode PermissionMode
	WorkDir        string
	RecursionLimit int
	Debug          bool
	// ExtraSystemPrompt is appended to the base coding-agent system prompt.
	ExtraSystemPrompt string
	// ThinkingBudget enables provider extended thinking when > 0. The
	// ladder is provider-mapped at model build time: Anthropic/GLM take it
	// as budget_tokens, DeepSeek as a plain thinking switch, and OpenAI as
	// reasoning_effort. ThinkingLevelsFor reports whether the current
	// model accepts it at all.
	ThinkingBudget int
}

// Default returns a sane default configuration. The model name is a
// placeholder; callers should override it (or it can be left for providers
// that have a default).
func Default() Config {
	return Config{
		Provider:       ProviderAnthropic,
		Model:          "claude-sonnet-4-5",
		MaxTokens:      8192,
		PermissionMode: ModeDefault,
		RecursionLimit: 100,
	}
}

// Normalize fills in zero-value fields with defaults. Provider validation
// is NOT here: with a host-injected ChatModel the provider string is
// informational only (issue #1 item 7), so the whitelist lives at the point
// of consumption — BuildModel rejects providers it cannot build.
func (c Config) Normalize() (Config, error) {
	out := c
	// Explicit is the contract: no default provider, no model-name
	// inference. Callers that want a canned posture take a preset
	// (engine.DefaultAnthropic / engine.DefaultOpenAI); the CLI layer
	// fills its own flag defaults. Anything empty here is a caller bug.
	if out.Provider == "" {
		return out, fmt.Errorf("config: provider is required — set it explicitly or via a preset (engine.DefaultAnthropic / engine.DefaultOpenAI)")
	}
	if out.Model == "" {
		return out, fmt.Errorf("config: model is required — set it explicitly or via a preset (engine.DefaultAnthropic / engine.DefaultOpenAI)")
	}
	if out.PermissionMode == "" {
		out.PermissionMode = ModeDefault
	}
	// No recursion pre-fill: agent.New owns the default (and the
	// MaxTurns-derived floor); pinning a number here would shadow it.
	if out.MaxTokens <= 0 {
		out.MaxTokens = 8192
	}
	if out.ThinkingBudget > 0 {
		if out.ThinkingBudget < MinThinkingBudget {
			out.ThinkingBudget = MinThinkingBudget
		}
		if out.ThinkingBudget > MaxThinkingBudget {
			out.ThinkingBudget = MaxThinkingBudget
		}
		// The API requires max_tokens > budget_tokens; raise the output cap
		// when the budget would swallow it (the two caps are linked).
		if out.MaxTokens <= out.ThinkingBudget {
			out.MaxTokens = out.ThinkingBudget + ThinkingOutputHeadroom
		}
	}
	if out.WorkDir == "" {
		out.WorkDir = "."
	}
	return out, nil
}

// Thinking-budget constraints (Anthropic extended thinking). The budget is
// clamped to [1024, 31999] (MAX_THINKING_TOKENS semantics), which keeps the
// 64k escalation cap comfortably above any budget.
const (
	MinThinkingBudget      = 1024
	MaxThinkingBudget      = 31999
	ThinkingOutputHeadroom = 8192
)

// Thinking levels are the user-facing names for extended-thinking budgets
// (a think / think hard / ultrathink ladder, condensed to four).
const (
	ThinkingLevelOff    = "off"
	ThinkingLevelLow    = "low"
	ThinkingLevelMedium = "medium"
	ThinkingLevelHigh   = "high"
)

// Budgets behind the named thinking levels.
const (
	ThinkingBudgetLow    = 4096
	ThinkingBudgetMedium = 10240
	ThinkingBudgetHigh   = MaxThinkingBudget
)

// ThinkingBudgetFor maps a level name (off | low | medium | high) to its
// token budget. ok is false for unknown names.
func ThinkingBudgetFor(level string) (int, bool) {
	switch level {
	case ThinkingLevelOff:
		return 0, true
	case ThinkingLevelLow:
		return ThinkingBudgetLow, true
	case ThinkingLevelMedium:
		return ThinkingBudgetMedium, true
	case ThinkingLevelHigh:
		return ThinkingBudgetHigh, true
	}
	return 0, false
}

// ThinkingLevel maps a token budget back to its level name. Budgets between
// levels round down to the level they satisfy.
func ThinkingLevel(budget int) string {
	switch {
	case budget <= 0:
		return ThinkingLevelOff
	case budget >= ThinkingBudgetHigh:
		return ThinkingLevelHigh
	case budget >= ThinkingBudgetMedium:
		return ThinkingLevelMedium
	default:
		return ThinkingLevelLow
	}
}

// thinkingLevels is the full ladder; providers return a subset (or none when
// the model cannot think).
var thinkingLevels = []string{ThinkingLevelLow, ThinkingLevelMedium, ThinkingLevelHigh}

// ThinkingLevelsFor reports which thinking levels the provider's model
// accepts (the provider template's capability check). An empty result means
// the model has no thinking mode — callers should disable the thinking
// selector. Detection is by model-name pattern — the reliable signal behind
// any gateway: the anthropic API gates thinking to claude 3.7+/4.x (GLM's
// Messages-compatible models ride the same shape from glm-4.5 on), OpenAI
// to the o-series / gpt-5 family (reasoning_effort), and DeepSeek models
// accept the thinking switch throughout (budget ignored, effort managed
// server-side).
func ThinkingLevelsFor(p Provider, model string) []string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return nil
	}
	switch p {
	case ProviderAnthropic:
		switch {
		// GLM's Messages-compatible models ride the anthropic shape.
		case strings.HasPrefix(m, "glm-4.5"), strings.HasPrefix(m, "glm-4.6"),
			strings.HasPrefix(m, "glm-4.7"), strings.HasPrefix(m, "glm-5"):
			return thinkingLevels
		case !strings.Contains(m, "claude"):
			return nil
		// 3.0 and 3.5 generations have no extended thinking.
		case strings.Contains(m, "claude-3-5"), isClaude3(m):
			return nil
		default:
			return thinkingLevels
		}
	case ProviderOpenAI:
		for _, prefix := range []string{"o1", "o3", "o4", "gpt-5", "deepseek"} {
			if strings.HasPrefix(m, prefix) {
				return thinkingLevels
			}
		}
		return nil
	default:
		return nil
	}
}

// isClaude3 matches the claude-3.x generation without a minor version
// (claude-3-opus, claude-3-haiku-…, claude-sonnet-3-…); 3.7 spells itself
// claude-3-7-… and is caught by the prefix before this runs.
func isClaude3(model string) bool {
	for _, prefix := range []string{"claude-3-", "claude-opus-3", "claude-sonnet-3", "claude-haiku-3"} {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}
	return false
}

// Adaptive-thinking model families (fork modelprofiles): these models run
// adaptive thinking by default, take the thinking level as output_config
// effort (WithEffort), and reject manual budget thinking per-request. The
// models.dev profiles drive the primary detection; these prefixes are the
// fallback for names the registry does not carry. Keep them in sync with the
// fork's assertValidModelConfiguration.
var anthropicAdaptivePrefixes = []string{"claude-opus-5", "claude-fable-5", "claude-sonnet-5-5"}

// samplingLockedPrefixes are the adaptive families that additionally reject
// any non-default sampling (top_k, top_p/temperature != 1).
var samplingLockedPrefixes = []string{"claude-fable-5", "claude-sonnet-5-5"}

func matchesAnyPrefix(model string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool {
		return strings.HasPrefix(model, p)
	})
}

// isAdaptiveThinkingModel reports whether an anthropic model name belongs to
// an adaptive-thinking family (effort-based levels, no manual budgets). The
// fork's models.dev profiles are the source of truth: a model whose profile
// declares reasoning_effort_levels is adaptive. Lookup is exact-match, so the
// dated snapshot suffix is stripped first (claude-opus-5-20260205 →
// claude-opus-5); names the registry does not carry (gateway aliases, not-yet
// materialized models) fall back to the prefix table.
func isAdaptiveThinkingModel(model string) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	if p, ok := modelprofiles.Lookup("anthropic", stripDateSuffix(name)); ok {
		return len(p.ReasoningEffortLevels()) > 0
	}
	return matchesAnyPrefix(name, anthropicAdaptivePrefixes)
}

// stripDateSuffix removes a trailing -YYYYMMDD snapshot suffix from an
// anthropic model name (modelprofiles keys are the base family names).
func stripDateSuffix(model string) string {
	if len(model) < 10 { // "-YYYYMMDD" must leave a non-empty name behind
		return model
	}
	tail := model[len(model)-9:]
	if tail[0] != '-' {
		return model
	}
	for _, r := range tail[1:] {
		if r < '0' || r > '9' {
			return model
		}
	}
	return model[:len(model)-9]
}

// rejectsSamplingParams reports whether an anthropic model name belongs to a
// family that accepts only default sampling parameters.
func rejectsSamplingParams(model string) bool {
	return matchesAnyPrefix(strings.ToLower(strings.TrimSpace(model)), samplingLockedPrefixes)
}

// ThinkingSupportNote explains, per provider, how levels map onto the
// provider's knobs (shown as the selector's hint).
func ThinkingSupportNote(p Provider) string {
	switch p {
	case ProviderOpenAI:
		return "OpenAI reasoning_effort"
	default:
		return ""
	}
}

// BuildModel constructs a language.ChatModel from the configuration using the
// partner adapters in langchain-golang. When a thinking budget is set it also
// enforces the provider invariants (budget within [1024, 31999] and a
// max_tokens cap above the budget) even on un-normalized input, so every
// construction site stays valid.
func BuildModel(cfg Config) (language.ChatModel, error) {
	if cfg.Provider == ProviderAnthropic && rejectsSamplingParams(cfg.Model) && cfg.Temperature > 0 {
		// Fail at construction instead of per-request: the API rejects any
		// non-default sampling on these families.
		return nil, fmt.Errorf("config: model %q accepts only default sampling; unset the temperature setting", cfg.Model)
	}
	if cfg.ThinkingBudget > 0 {
		if cfg.ThinkingBudget < MinThinkingBudget {
			cfg.ThinkingBudget = MinThinkingBudget
		}
		if cfg.ThinkingBudget > MaxThinkingBudget {
			cfg.ThinkingBudget = MaxThinkingBudget
		}
		if cfg.MaxTokens <= cfg.ThinkingBudget {
			cfg.MaxTokens = cfg.ThinkingBudget + ThinkingOutputHeadroom
		}
	}
	opts := []modelconfig.Option{modelconfig.WithModel(cfg.Model)}
	if hc := modelHTTPClient(); hc != nil {
		// One connection per provider request: gateways that close keep-alive
		// connections after a stream would otherwise reset the next reused
		// request ("context canceled" mid-turn). See modelhttp.go.
		opts = append(opts, modelconfig.WithHTTPClient(hc))
	}
	if cfg.APIKey != "" {
		opts = append(opts, modelconfig.WithAPIKey(cfg.APIKey))
	}
	if cfg.BaseURL != "" {
		opts = append(opts, modelconfig.WithBaseURL(cfg.BaseURL))
	}
	if cfg.MaxTokens > 0 {
		opts = append(opts, modelconfig.WithMaxTokens(cfg.MaxTokens))
	}
	if cfg.Temperature > 0 {
		opts = append(opts, modelconfig.WithTemperature(cfg.Temperature))
	}
	switch cfg.Provider {
	case ProviderAnthropic:
		if isAdaptiveThinkingModel(cfg.Model) {
			// Adaptive-thinking families: no manual budget thinking (the API
			// rejects it); the level rides output_config effort instead.
			am := anthropic.NewChatModel(opts...)
			if cfg.ThinkingBudget > 0 {
				am = am.WithEffort(ThinkingLevel(cfg.ThinkingBudget))
			}
			return withName(am, cfg.Model), nil
		}
		// Vendor gateways that mirror the Messages schema (GLM's
		// open.bigmodel.cn/api/anthropic) reach this branch through
		// --base-url; their thinking rides the same budget_tokens schema.
		// Finish-signal checking is pinned on: the fork enables it by
		// default only against Anthropic's own API, and every model built
		// here carries the shared HTTP client, so without pinning a stream
		// cut mid-flight would silently pass as a complete reply.
		am := anthropic.NewChatModel(append(slices.Clone(opts), anthropic.WithRequireFinishSignal(true))...)
		if cfg.ThinkingBudget > 0 {
			am = am.WithThinking(map[string]any{
				"type":          "enabled",
				"budget_tokens": cfg.ThinkingBudget,
			})
		}
		return withName(am, cfg.Model), nil
	case ProviderOpenAI:
		// The OpenAI partner defaults to the Responses API, whose input
		// schema (function_call_output items) is not understood by the
		// OpenAI-COMPATIBLE gateways users point base-url at (DeepSeek and
		// friends reject the tool-result shape with a 400). The classic
		// Chat Completions API is the lowest common denominator for every
		// compatible endpoint, including OpenAI itself, so it is the
		// default here.
		// WithReasoningContentKwargs surfaces the deepseek/OpenRouter
		// reasoning fields the generic ChatOpenAI path drops (fork #2,
		// v0.16.1): read-side only — no outbound wire change, absent on
		// gateways that never send them. WithRequireFinishSignal pins the
		// finish-signal check on: the fork defaults it to OpenAI's own API
		// only, and these models always carry a base-url (gateway) and the
		// shared HTTP client, so without pinning a truncated stream would
		// silently pass as a complete reply (fork v0.17.0, #42351).
		om := openai.NewChatModel(opts...).WithChatCompletions().WithReasoningContentKwargs().WithRequireFinishSignal(true)
		if cfg.ThinkingBudget > 0 {
			// The budget ladder is translated to reasoning_effort; the
			// effort knob is what the Chat Completions API accepts.
			om = om.WithReasoningEffort(ThinkingLevel(cfg.ThinkingBudget))
		}
		return withName(om, cfg.Model), nil
	default:
		return nil, fmt.Errorf("config: unknown provider %q", cfg.Provider)
	}
}
