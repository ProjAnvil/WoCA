package agent

import (
	"context"
	"testing"
)

// The turn ordinal round-trips through the ctx (nil-safe when absent).
func TestPromptTurnCtx(t *testing.T) {
	if got := PromptTurnFrom(context.Background()); got != 0 {
		t.Fatalf("bare ctx turn = %d, want 0", got)
	}
	ctx := WithPromptTurn(context.Background(), 7)
	if got := PromptTurnFrom(ctx); got != 7 {
		t.Fatalf("round trip = %d, want 7", got)
	}
}

// The tool observer reads back nil-safe.
func TestToolObserverCtx(t *testing.T) {
	if ToolObserverFrom(context.Background()) != nil {
		t.Fatal("bare ctx must carry no observer")
	}
	var seen ToolEvent
	ctx := WithToolObserver(context.Background(), func(ev ToolEvent) { seen = ev })
	observeTool(ctx, ToolEvent{Phase: ToolPhaseStart, Name: "x"})
	if seen.Phase != ToolPhaseStart || seen.Name != "x" {
		t.Fatalf("observer round trip = %+v", seen)
	}
	observeTool(context.Background(), ToolEvent{Phase: ToolPhaseStart}) // nil path must not panic
}
