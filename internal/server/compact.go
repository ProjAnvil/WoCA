package server

// The /compact command: the web form's counterpart of the console's /compact
// (agent.ForceCompact) — the session's history is summarized on demand. It
// runs as a command run (see startCommandRun), so it orders against the
// session's other runs, and the history it returns is what the next run
// loads.

import (
	"context"
	"errors"
	"fmt"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/internal/agent"
	"github.com/projanvil/woca/internal/tokens"
)

// compactSession summarizes the session history and returns the history to
// keep with a one-line report for the chat.
func (s *Server) compactSession(ctx context.Context, history []messages.Message) ([]messages.Message, string) {
	before := tokens.Estimate(history)
	out, err := s.agent.ForceCompact(ctx, history)
	switch {
	case errors.Is(err, agent.ErrCompactUnavailable):
		return history, "nothing to compact (no summarizer model is configured)"
	case errors.Is(err, agent.ErrCompactBlocked):
		return history, "compaction was blocked by a PreCompact hook"
	case err != nil:
		return history, "Error: " + err.Error()
	}
	if len(out) == len(history) && tokens.Estimate(out) >= before {
		return history, fmt.Sprintf("nothing to compact (the conversation is a single turn, ~%d tokens)", before)
	}
	return out, fmt.Sprintf("context compacted: ~%d tokens before, ~%d after", before, tokens.Estimate(out))
}
