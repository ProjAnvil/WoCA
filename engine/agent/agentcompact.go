// agentcompact.go is the Agent type's compaction family: the explicit
// ForceCompact, the automatic threshold compaction the run loop applies,
// and the summarizer wiring they share.

package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/compact"
)

// CompactHistory compacts history when auto-compaction is enabled and the
// token estimate exceeds the threshold; otherwise it returns history unchanged.
// It first snips old tool results and micro-compacts large ones, then (if still
// over budget) summarizes the head. After maxCompactFails consecutive
// summarization failures the breaker trips and auto-compaction is skipped.
func (a *Agent) CompactHistory(ctx context.Context, history []messages.Message) []messages.Message {
	if a.compactThreshold() <= 0 || a.summarizerModel() == nil {
		return history
	}
	if a.autoCompactTripped() {
		return history // breaker tripped; /compact can still force it
	}
	// The error is the summarizer's; the breaker above is what acts on it.
	out, _ := a.autoCompact(ctx, history)
	return out
}

// ErrCompactUnavailable is returned by ForceCompact when no summarizer is
// configured, so there is nothing to summarize with.
var ErrCompactUnavailable = errors.New("agent: compaction needs a summarizer model")

// ErrCompactBlocked is returned by ForceCompact when a PreCompact hook
// refused the compaction.
var ErrCompactBlocked = errors.New("agent: compaction blocked by a PreCompact hook")

// ForceCompact compacts history on demand (the /compact command): the
// manual rule, whatever the auto-compact threshold is — everything ahead of
// the latest turn is summarized and that turn stays. It ignores — and on
// success resets — the auto-compaction breaker. It reports
// ErrCompactUnavailable, ErrCompactBlocked, or the summarizer's error; a
// conversation with nothing ahead of its latest turn comes back unchanged
// without one.
func (a *Agent) ForceCompact(ctx context.Context, history []messages.Message) ([]messages.Message, error) {
	summarizer := a.summarizerModel()
	if summarizer == nil {
		return history, ErrCompactUnavailable
	}
	if h := a.hooksFor(ctx); h != nil {
		if _, blocked, err := h.PreCompact(ctx); err == nil && blocked {
			return history, ErrCompactBlocked
		}
	}
	// The kept turn may hold a quarter of the auto-compact tail budget: a
	// manual compaction frees more than the automatic one.
	keep := 0
	if limit := a.compactThreshold(); limit > 0 {
		keep = limit / 4
	}
	out, err := compact.CompactKeepingLastTurn(ctx, history, keep, SummarizeWithModel(summarizer))
	if err != nil {
		return history, fmt.Errorf("agent: summarize: %w", err)
	}
	a.compactMu.Lock()
	a.compactFails = 0
	a.compactMu.Unlock()
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.PostCompact(ctx)
	}
	return out, nil
}

// autoCompact runs the auto-compaction pipeline: old tool results are
// snipped and large ones micro-compacted, then a history still over the
// limit has its head summarized. A failed summary counts against the
// breaker.
func (a *Agent) autoCompact(ctx context.Context, history []messages.Message) ([]messages.Message, error) {
	if h := a.hooksFor(ctx); h != nil {
		if _, blocked, err := h.PreCompact(ctx); err == nil && blocked {
			return history, nil // PreCompact hook blocked compaction
		}
	}
	limit := a.compactThreshold()
	history = compact.Snip(history, limit*4)
	history = compact.Microcompact(history, 10, 2000)
	if compact.EstimateTokens(history) <= limit {
		return history, nil
	}
	out, err := compact.Compact(ctx, history, limit, SummarizeWithModel(a.summarizerModel()))
	if err != nil {
		a.compactMu.Lock()
		a.compactFails++
		a.compactMu.Unlock()
		return history, fmt.Errorf("agent: summarize: %w", err)
	}
	a.compactMu.Lock()
	a.compactFails = 0
	a.compactMu.Unlock()
	// Go compact injectors (spec 2026-12-09 §6.5): re-establish
	// constraints the summary would otherwise drop, appended to the
	// compacted history's system side.
	if inj := a.compactInjection(ctx); inj != "" && len(out) > 0 && out[0].Role == messages.RoleSystem {
		out[0].Content += "\n\n" + strings.TrimRight(inj, "\n")
	}
	if h := a.hooksFor(ctx); h != nil {
		_, _ = h.PostCompact(ctx)
	}
	return out, nil
}

// SummarizeWithModel builds a compact.SummaryWriter from a chat model. The
// summary streams, as the conversation does: compaction then depends on the
// one transport the run itself depends on (a non-streaming call is a second
// path on every provider and gateway, and a long one is a request that
// stays silent until it completes).
func SummarizeWithModel(m language.ChatModel) compact.SummaryWriter {
	return func(ctx context.Context, msgs []messages.Message) (string, error) {
		prompt := "Summarize this conversation concisely, preserving key facts, decisions, and any pending work:\n\n" + messages.BufferString(msgs)
		reply, err := streamMessage(ctx, m, []messages.Message{messages.Human(prompt)})
		if err != nil {
			return "", err
		}
		return reply.Content, nil
	}
}
