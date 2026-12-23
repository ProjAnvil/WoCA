package agent

import (
	"testing"
)

// TestPromptTurnCtx: given a bare context and one carrying turn 7,
// When PromptTurnFrom reads each,
// Then the bare ctx yields 0 (nil-safe when absent) and the value
// round-trips.
func TestPromptTurnCtx(t *testing.T) {
	if got := PromptTurnFrom(t.Context()); got != 0 {
		t.Fatalf("bare ctx turn = %d, want 0", got)
	}
	ctx := WithPromptTurn(t.Context(), 7)
	if got := PromptTurnFrom(ctx); got != 7 {
		t.Fatalf("round trip = %d, want 7", got)
	}
}

// TestToolObserverCtx: given a bare context, one carrying a tool observer,
// and a bare observeTool call,
// When each reads/fires,
// Then the bare ctx carries no observer, the installed observer receives
// the event, and the nil path does not panic.
func TestToolObserverCtx(t *testing.T) {
	if ToolObserverFrom(t.Context()) != nil {
		t.Fatal("bare ctx must carry no observer")
	}
	var seen ToolEvent
	ctx := WithToolObserver(t.Context(), func(ev ToolEvent) { seen = ev })
	observeTool(ctx, ToolEvent{Phase: ToolPhaseStart, Name: "x"})
	if seen.Phase != ToolPhaseStart || seen.Name != "x" {
		t.Fatalf("observer round trip = %+v", seen)
	}
	observeTool(t.Context(), ToolEvent{Phase: ToolPhaseStart}) // nil path must not panic
}
