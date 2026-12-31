package agent

import (
	"context"
	"testing"
)

// Given a plain ctx, When WithCallOrigin stamps the spawning identity,
// Then the call-id carrier reads back downstream (the shell-owner half is
// tools.WithShellOwner's own tested composition).
func TestWithCallOrigin(t *testing.T) {
	ctx := WithCallOrigin(context.Background(), "call-9", "run-7")
	if got := toolCallIDFrom(ctx); got != "call-9" {
		t.Fatalf("toolCallIDFrom = %q, want call-9", got)
	}
	if WithCallOrigin(context.Background(), "", "") == nil {
		t.Fatal("WithCallOrigin returned a nil ctx")
	}
}
