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
	"strings"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/machinetag"
	"github.com/projanvil/woca/engine/tokens"
)

// parseCompactPrompt resolves the /compact harness command from a run
// prompt: the bare form runs with no focus directive, "/compact keep the
// API work" passes the free text along to the summarizer. The command word
// must stand alone — "/compaction" is an ordinary prompt — and surrounding
// whitespace is tolerated as the bare form already is.
func parseCompactPrompt(prompt string) (instructions string, isCommand bool) {
	fields := strings.Fields(prompt)
	if len(fields) == 0 || fields[0] != "/compact" {
		return "", false
	}
	return strings.Join(fields[1:], " "), true
}

// compactSession summarizes the session history and returns the history to
// keep with the report for the chat: the machine tag
// machinetag.CompactedTag builds on success (the command run streams it as
// its delta and persists it as its AI message, so the web renders the same
// localized card the auto path's compaction event shows), plain English
// prose on a refusal (rare and informative — it stays assistant text).
// instructions is the command's free-text focus directive ("" for the bare
// form); it rides the summarizer prompt as a trailing directive line.
func (s *Server) compactSession(ctx context.Context, history []messages.Message, instructions string) ([]messages.Message, string) {
	before := tokens.Estimate(history)
	out, err := s.agent.ForceCompact(ctx, history, instructions)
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
	return out, machinetag.CompactedTag(before, tokens.Estimate(out))
}
