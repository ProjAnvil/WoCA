package agent

import (
	"github.com/projanvil/langchain-golang/core/language"

	"github.com/projanvil/woca/internal/config"
)

// AutoCompactThreshold is the CompactThreshold value that derives the
// auto-compact limit from the live model's context window instead of a
// fixed number: a switch to a smaller-window model then compacts before the
// first request to that model. A model whose window is unknown keeps
// auto-compaction off; reactive compaction still covers it.
const AutoCompactThreshold = -1

// autoCompactWindowShare is the share of the model's context window the
// conversation history may fill before the derived auto-compaction triggers.
// The remainder covers what the history check does not see — the system
// prompt, the tool schemas, the output reserve — and estimator error.
const autoCompactWindowShare = 80

// CompactionNote reports on a run's stream that the conversation was
// summarized ahead of a model request; Before and After are the token
// estimates around it. It is not a chat delta — renderers surface it as a
// status line or a system notice, never as the run's answer.
type CompactionNote struct {
	Before int
	After  int
}

// compactThreshold is the token limit the compaction pipeline applies to the
// history estimate: the configured number (negative values other than
// AutoCompactThreshold disable), or the derived share of the live model's
// context window.
func (a *Agent) compactThreshold() int {
	if a.compactLimit == AutoCompactThreshold {
		return config.ContextWindowFor(a.CurrentModelName()) * autoCompactWindowShare / 100
	}
	return max(a.compactLimit, 0)
}

// summarizerModel returns the model summarization runs on. SetModel swaps
// it, so read it through here rather than the field.
func (a *Agent) summarizerModel() language.ChatModel {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.summarizer
}

// autoCompactTripped reports whether the auto-compaction breaker is open.
func (a *Agent) autoCompactTripped() bool {
	a.compactMu.Lock()
	defer a.compactMu.Unlock()
	return a.compactFails >= maxCompactFails
}
