// One-shot completion (spec 2026-12-09 §6.6): the minimal entry — the
// model only. No graph, tools, hooks, permissions, memory, or
// checkpointing; kbcli's condense/translate/rerank lane.

package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
)

// Complete runs ONE model invocation — the system and user prompt
// verbatim — and returns the reply text. It builds only the chat model
// (the same construction the full assembly uses); a host-supplied
// ChatModel (WithChatModel) wins over the provider strings.
//
// Only the model options apply (WithModelSpec/WithChatModel or the
// provider strings, plus MaxTokens/Temperature/ThinkingBudget). Every
// session-plane option is REJECTED with an explicit error — "the model
// only" is enforced, not implied, so a host cannot mistake silently
// ignored options (skills, tools, prompts) for loaded ones (issue #3).
func Complete(ctx context.Context, system, user string, opts ...Option) (string, error) {
	var o Options
	for _, fn := range opts {
		fn(&o)
	}
	if inert := completeInertOptions(o); len(inert) > 0 {
		return "", fmt.Errorf("engine: Complete is one bare model invocation and ignores %s — pass model options only, or use engine.NewSession for the assembled agent",
			strings.Join(inert, ", "))
	}
	if o.Model.Model != nil {
		return completeWith(ctx, o.Model.Model, system, user)
	}
	if o.Model.Name == "" {
		return "", fmt.Errorf("engine: Complete needs a model (WithModel/WithProvider or WithChatModel)")
	}
	cfg := config.Config{
		Provider:       config.Provider(o.Model.Provider),
		Model:          o.Model.Name,
		APIKey:         o.Model.APIKey,
		BaseURL:        o.Model.BaseURL,
		MaxTokens:      o.MaxTokens,
		Temperature:    o.Temperature,
		ThinkingBudget: o.ThinkingBudget,
	}
	cfg, err := cfg.Normalize()
	if err != nil {
		return "", err
	}
	m, err := config.BuildModel(cfg)
	if err != nil {
		return "", err
	}
	return completeWith(ctx, m, system, user)
}

func completeWith(ctx context.Context, m language.ChatModel, system, user string) (string, error) {
	in := []messages.Message{messages.System(system), messages.Human(user)}
	reply, err := m.Invoke(ctx, in)
	if err != nil {
		return "", err
	}
	return reply.Content, nil
}

// completeInertOptions names every session-plane option found set in o —
// the options only NewSession's assembly honors. Complete calls this
// before building the model and refuses the call rather than accepting
// options that would do nothing. Every non-model field of Options MUST
// appear here; TestCompleteCoversAllOptionsFields enforces the coverage
// when Options grows.
func completeInertOptions(o Options) []string {
	var inert []string
	if o.Model.FallbackModel != "" {
		inert = append(inert, "WithFallbackModel")
	}
	if o.Prompt != nil {
		inert = append(inert, "WithSystemPrompt")
	}
	if len(o.Tools) > 0 {
		inert = append(inert, "WithTools")
	}
	if o.ToolRegistry != nil {
		inert = append(inert, "WithToolRegistry")
	}
	if o.NoBuiltinTools {
		inert = append(inert, "WithoutBuiltinTools")
	}
	if len(o.MCPServers) > 0 {
		inert = append(inert, "WithMCPServers")
	}
	if len(o.MCPServerSpecs) > 0 {
		inert = append(inert, "WithMCPServerSpecs")
	}
	if o.A2A != nil {
		inert = append(inert, "WithAgent2Agent")
	}
	if o.Permission.Mode != "" {
		inert = append(inert, "WithPermissionMode")
	}
	if len(o.Permission.Rules.Allow) > 0 || len(o.Permission.Rules.Deny) > 0 || len(o.Permission.Rules.Ask) > 0 {
		inert = append(inert, "WithPermissionRules")
	}
	if len(o.Permission.AllowCommands) > 0 {
		inert = append(inert, "WithAllowCommands")
	}
	if len(o.Permission.DenyCommands) > 0 {
		inert = append(inert, "WithDenyCommands")
	}
	if o.Limits.MaxTurns != 0 {
		inert = append(inert, "WithMaxTurns")
	}
	if o.Limits.MaxToolRounds != 0 {
		inert = append(inert, "WithMaxToolRounds")
	}
	if o.Limits.OutputTokenBudget != 0 {
		inert = append(inert, "WithOutputTokenBudget")
	}
	if o.Limits.WallClock != 0 {
		inert = append(inert, "WithWallClockTimeout")
	}
	if o.Limits.IdleTimeout != 0 {
		inert = append(inert, "WithIdleTimeout")
	}
	if o.Interrupts.Handler != nil {
		inert = append(inert, "WithInterruptHandler")
	}
	if o.Interrupts.Deferred {
		inert = append(inert, "WithDeferredInterrupts")
	}
	if o.Memory.Engine != nil {
		inert = append(inert, "WithMemoryEngine")
	}
	if o.Memory.Disabled {
		inert = append(inert, "WithoutMemory")
	}
	if o.Storage.Saver != nil {
		inert = append(inert, "WithCheckpointSaver")
	}
	if o.Logging.Output != nil {
		inert = append(inert, "WithLogOutput")
	}
	if o.Logging.Level != "" {
		inert = append(inert, "WithLogLevel")
	}
	if o.Workdir != "" {
		inert = append(inert, "WithWorkdir")
	}
	if o.CheckpointDir != "" {
		inert = append(inert, "WithCheckpointDir")
	}
	if o.Sandbox != "" {
		inert = append(inert, "WithSandbox")
	}
	if o.AutoCompactThreshold > 0 {
		inert = append(inert, "WithAutoCompact")
	}
	if o.AutoCompactDisabled {
		inert = append(inert, "WithoutAutoCompact")
	}
	if o.Settings != nil {
		inert = append(inert, "WithSettingsStore")
	}
	if len(o.Plugins) > 0 {
		inert = append(inert, "WithPlugins")
	}
	if len(o.Telemetry) > 0 {
		inert = append(inert, "WithTelemetry")
	}
	if len(o.Middlewares) > 0 {
		inert = append(inert, "WithMiddleware")
	}
	if o.ConfigRoot != "" {
		inert = append(inert, "WithConfigRoot")
	}
	if o.NoHostImports {
		inert = append(inert, "WithoutHostImports")
	}
	if o.StreamDeltas {
		inert = append(inert, "WithStreamDeltas")
	}
	if o.Stateless {
		inert = append(inert, "WithStatelessTurns")
	}
	if o.ThreadID != "" {
		inert = append(inert, "WithThreadID")
	}
	if len(o.SeedTranscript) > 0 {
		inert = append(inert, "WithTranscript")
	}
	return inert
}
