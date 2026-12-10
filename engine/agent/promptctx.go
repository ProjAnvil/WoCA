package agent

import "context"

// The host prompt seam's turn ordinal: the engine's Session numbers its
// turns (1-based) and stashes the number on the run context, so a host
// SystemPrompt implementation can branch on the conversation's position
// without the agent tracking it.

type promptTurnKey struct{}

// WithPromptTurn stamps the turn ordinal onto ctx (1-based).
func WithPromptTurn(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, promptTurnKey{}, n)
}

// PromptTurnFrom reads the stamped turn ordinal (0 when absent — bare
// runs, subagents).
func PromptTurnFrom(ctx context.Context) int {
	if n, ok := ctx.Value(promptTurnKey{}).(int); ok {
		return n
	}
	return 0
}
