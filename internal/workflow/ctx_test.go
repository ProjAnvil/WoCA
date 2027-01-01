package workflow

import (
	"context"
	"testing"

	"github.com/projanvil/woca/engine/tracing"
)

// withSessionScope tags ctx the way every server-driven run does
// (internal/server/runs.go), so the tool can resolve its session.
func withSessionScope(ctx context.Context, sessionID string) context.Context {
	return tracing.WithRun(ctx, "run-x", sessionID)
}

// resetActiveStatuses swaps the process registry for the test.
func resetActiveStatuses(t *testing.T) {
	t.Helper()
	old := activeStatuses
	activeStatuses = NewStatuses()
	t.Cleanup(func() { activeStatuses = old })
}
