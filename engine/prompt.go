// The prompt plane (spec 2026-12-09 §3): the system prompt is an
// interface instance, not a strategy enum. The engine calls ForTurn once
// per run; hosts implement it for per-user, per-locale, per-request
// prompts (the ctx is the run's — stash whatever the turn needs on it).

package engine

import "context"

// SystemPrompt supplies the system prompt for one turn. The engine
// invokes ForTurn with the run's context per model run; ONLY the
// engine's own DefaultPrompt is cached (per workspace+model) — every
// other implementation is called fresh each turn and its results are
// never cached. While a non-default prompt is installed, runtime prompt
// swaps (SetSystemPrompt-style) are inert: ForTurn is consulted every
// turn regardless.
type SystemPrompt interface {
	ForTurn(ctx context.Context, req PromptRequest) string
}

// PromptRequest carries what the prompt may branch on.
type PromptRequest struct {
	Workdir string
	Model   string
	Turn    int // ordinal of the turn within the session, 1-based
}

// DefaultPrompt is the harness build (prompt.BuildWithStyle + workspace
// context + skill manifest), cached per workspace+model — the CLI
// posture. The zero value is the default.
type DefaultPrompt struct{}

// ForTurn is never called on DefaultPrompt directly (the bridge keeps
// the cached agentbuild path); it exists so DefaultPrompt satisfies the
// interface for AppendTo composition.
func (DefaultPrompt) ForTurn(ctx context.Context, req PromptRequest) string {
	return "" // the harness build; the bridge handles it natively.
}

// StaticPrompt returns text verbatim — no harness banner, no skill
// preamble, no cache. Corpit's per-agent full-prompt shape.
func StaticPrompt(text string) SystemPrompt { return staticPrompt(text) }

type staticPrompt string

func (s staticPrompt) ForTurn(ctx context.Context, req PromptRequest) string { return string(s) }

// AppendTo composes base with an appended section (base + "\n\n" +
// extra). AppendTo(DefaultPrompt{}, extra) is exactly today's
// WithSystemPrompt semantics (the cached harness build plus the extra
// text).
func AppendTo(base SystemPrompt, extra string) SystemPrompt {
	return appendedPrompt{base: base, extra: extra}
}

type appendedPrompt struct {
	base  SystemPrompt
	extra string
}

func (a appendedPrompt) ForTurn(ctx context.Context, req PromptRequest) string {
	base := ""
	if a.base != nil {
		if d, ok := a.base.(DefaultPrompt); ok {
			_ = d // the harness build is unavailable here; the bridge
			// routes AppendTo(DefaultPrompt, …) down the cached native
			// path, so this arm only runs for non-default bases.
		} else {
			base = a.base.ForTurn(ctx, req)
		}
	}
	if base == "" {
		return a.extra
	}
	return base + "\n\n" + a.extra
}
