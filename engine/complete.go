// One-shot completion (spec 2026-12-09 §6.6): the minimal entry — the
// model only. No graph, tools, hooks, permissions, memory, or
// checkpointing; kbcli's condense/translate/rerank lane.

package engine

import (
	"context"
	"fmt"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
)

// Complete runs ONE model invocation — the system and user prompt
// verbatim — and returns the reply text. It builds only the chat model
// (the same construction the full assembly uses); a host-supplied
// ChatModel (WithChatModel) wins over the provider strings.
func Complete(ctx context.Context, system, user string, opts ...Option) (string, error) {
	var o Options
	for _, fn := range opts {
		fn(&o)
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
