package agent

import (
	"context"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
)

// ToolEvent is one tool-lifecycle observation (spec 2026-12-09 §4.3),
// emitted at the tools node's decision points: a start before execution,
// an end after it (with duration and outcome), and an end-denied for
// calls the permission layer refused (those never start — no start event
// is emitted for them). Speculative futures report nothing (they are
// speculative until the tools node consumes them).
type ToolEvent struct {
	Phase      string         `json:"-"` // ToolPhaseStart | ToolPhaseEnd
	CallID     string         `json:"call_id"`
	Name       string         `json:"name"`
	Args       map[string]any `json:"args,omitempty"`        // start only
	Denied     bool           `json:"denied,omitempty"`      // end: refused by the permission layer
	Err        string         `json:"error,omitempty"`       // end: failure text ("Error: …" content)
	Result     string         `json:"result,omitempty"`      // end: truncated result content
	DurationMS int64          `json:"duration_ms,omitempty"` // end
}

// Tool lifecycle phases.
const (
	ToolPhaseStart = "start"
	ToolPhaseEnd   = "end"
)

// ToolObserver receives tool lifecycle events as they happen, called
// from the executing goroutine(s) — parallel tool calls interleave.
type ToolObserver func(ev ToolEvent)

type toolObserverKey struct{}

// WithToolObserver stashes a tool lifecycle observer onto ctx (the
// engine injects the Session's event-channel observer here).
func WithToolObserver(ctx context.Context, obs ToolObserver) context.Context {
	return context.WithValue(ctx, toolObserverKey{}, obs)
}

// ToolObserverFrom reads the stashed observer (nil when absent — bare
// runs, subagents without one).
func ToolObserverFrom(ctx context.Context) ToolObserver {
	if obs, ok := ctx.Value(toolObserverKey{}).(ToolObserver); ok {
		return obs
	}
	return nil
}

// TruncateToolContent bounds the result/error text an event carries
// (transcripts stay unbounded; events are the progress lane).
func TruncateToolContent(s string, max int) string {
	if max <= 0 {
		max = 400
	}
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// observeTool is the emission helper the tools node uses: a nil observer
// is a no-op.
func observeTool(ctx context.Context, ev ToolEvent) {
	if obs := ToolObserverFrom(ctx); obs != nil {
		obs(ev)
	}
}

// toolEndEvent classifies one finished execution from its result content
// (execute converts tool and infrastructure failures into "Error: …"
// content — that prefix marks the error lane).
func toolEndEvent(call messages.ToolCall, content string, d time.Duration) ToolEvent {
	ev := ToolEvent{
		Phase:      ToolPhaseEnd,
		CallID:     call.ID,
		Name:       call.Name,
		Result:     TruncateToolContent(content, 400),
		DurationMS: d.Milliseconds(),
	}
	if strings.HasPrefix(content, "Error: tool use denied") {
		ev.Denied = true
		ev.Err = TruncateToolContent(content, 400)
		ev.Result = ""
	} else if strings.HasPrefix(content, "Error:") {
		ev.Err = TruncateToolContent(content, 400)
		ev.Result = ""
	}
	return ev
}
