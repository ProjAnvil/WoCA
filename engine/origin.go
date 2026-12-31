package engine

import (
	"context"
	"fmt"
)

// SessionOrigin names what a bound session is bound to: the run and the
// tool call that spawned it, and the conversation thread it continues.
// Workflow task sessions — and any host-driven derived conversation —
// enter the engine through BindSession instead of Session, so their work
// attributes to the spawning conversation instead of surfacing as
// unrelated sessions.
type SessionOrigin struct {
	// RunID is the spawning run's id. It rides every turn's ctx as the
	// shell-owner attribution: the command-run ledger and undo grouping
	// follow it.
	RunID string
	// CallID is the spawning tool call's id. Per-run keys (the spec-run
	// id suffix) and the ledger follow it.
	CallID string
	// Thread is the conversation thread the session continues: one value
	// across tasks on the same workflow agent keeps one conversation
	// (checkpoint state keys on the thread); a fresh value starts one.
	Thread string
}

// BindSession mints a session bound to origin: the session rekeys onto
// origin.Thread, and every turn's run ctx carries the origin attribution
// (agent.WithCallOrigin), so undo, the command ledger, and tenant
// propagation group the session's work under the spawning run. All three
// fields are required — a half-specified origin is refused, never
// silently degraded to an unbound session.
func (e *Engine) BindSession(ctx context.Context, origin SessionOrigin) (*Session, error) {
	if origin.RunID == "" || origin.CallID == "" || origin.Thread == "" {
		return nil, fmt.Errorf("engine: SessionOrigin requires RunID, CallID, and Thread (got RunID=%q CallID=%q Thread=%q)", origin.RunID, origin.CallID, origin.Thread)
	}
	s, err := e.Session(ctx)
	if err != nil {
		return nil, err
	}
	s.sessionID = origin.Thread
	s.origin = &origin
	return s, nil
}
