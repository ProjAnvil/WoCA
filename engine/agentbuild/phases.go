package agentbuild

import (
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/settings"
)

// resolveChatConfig folds flags over database settings (flag wins) and
// assembles the normalized chat-model configuration — provider defaults,
// key resolution order, and the runtime-switchable thinking budget.
func resolveChatConfig(opts Options, dbSettings settings.Settings, st settings.Source, mode config.PermissionMode, workdir string) (config.Config, error) {
	provider := opts.Provider
	if provider == "" {
		provider = dbSettings.Provider
	}
	modelName := opts.Model
	if modelName == "" {
		modelName = dbSettings.Model
	}
	if modelName == "" {
		// The CLI posture's flag default (the engine API requires an
		// explicit model and never reaches this fill).
		modelName = config.ProviderDefaultModel(config.Provider(provider))
	}
	maxTokens := opts.MaxTokens
	if maxTokens == 0 {
		maxTokens = dbSettings.MaxTokens
	}
	temperature := opts.Temperature
	if temperature == 0 {
		temperature = dbSettings.Temperature
	}
	// Runtime-switchable thinking budget (chat UI /thinking): the startup
	// flag wins when pinned, otherwise the persisted setting applies.
	thinkingBudget := opts.ThinkingBudget
	if thinkingBudget == 0 {
		thinkingBudget = dbSettings.ThinkingBudget
	}

	cfg := config.Config{
		Provider:          config.Provider(provider),
		Model:             modelName,
		APIKey:            ResolveKey(opts.APIKey, provider, st),
		BaseURL:           ResolveBaseURL(opts.BaseURL, provider, dbSettings),
		MaxTokens:         maxTokens,
		Temperature:       temperature,
		PermissionMode:    mode,
		WorkDir:           workdir,
		ExtraSystemPrompt: opts.ExtraPrompt,
		ThinkingBudget:    thinkingBudget,
	}
	return cfg.Normalize()
}
