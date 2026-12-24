// dispatch.go is the queue-dispatch plane (WOCA_RUN_DISPATCH=queue): runs
// enqueue into the shared run-queue instead of executing in-process, with
// workspace resolution and terminal-cancellation riding the ledger. The
// in-process admission path stays in runs.go.

package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/platform/tenancy"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/wocadb"
)

// errNoSandboxExecutor is returned by enqueueRun (and surfaced as HTTP 503)
// when no live sandbox-capable executor acked recently — a queued off-host
// run must never wait on an executor that cannot execute it sandboxed.
var errNoSandboxExecutor = errors.New("no sandbox-capable executor available")

// errSandboxBinding is returned by enqueueRun (and surfaced as HTTP 503)
// when a dispatched run's workspace could not be bound to a sandbox
// workspace identity (the executor proxy is unreachable or refused): the
// run fails closed instead of dispatching without a workspace the executor
// could route to.
var errSandboxBinding = errors.New("sandbox workspace binding unavailable")

// sandboxAckLiveWindow bounds how old an executor's capability ack may be
// to count as live (the executor heartbeat refreshes every 10s, design
// §10.2 M-4).
const sandboxAckLiveWindow = 15 * 1000 // ms

// hasLiveExecutor reports whether an executor acked the sandbox capability
// inside the live window (spec §3.5: only executor acks gate off-host
// runs — the worker role does not qualify).
func (s *Server) hasLiveExecutor() bool {
	if s.ackDB == nil {
		return false
	}
	acks, err := s.ackDB.ConfigAcks()
	if err != nil {
		s.log.Warn().Err(err).Msg("sandbox dispatch check: config_acks read failed")
		return false
	}
	now := wocadb.Now()
	for _, a := range acks {
		if a.Role != "executor" {
			continue
		}
		if now-a.UpdatedAt > sandboxAckLiveWindow {
			continue
		}
		if slices.Contains(strings.Split(a.Capabilities, ","), "sandbox") {
			return true
		}
	}
	return false
}

// enqueueRun dispatches a run to the shared queue for a woca executor to
// execute (Phase 3 wiring): the run is born queued with its prompt and
// execution environment in the config snapshot, the cross-instance
// one_active_run_per_session constraint is the admission gate, and SSE
// streams the ledger's run_events (serveLedgerRunEvents) no matter which
// instance executes. The returned Run is a stub holding only the id — it is
// deliberately not registered, so run-scoped SSE falls through to the
// ledger path (a registered run with no local execution would subscribe
// clients to a stream that never fires).
func (s *Server) enqueueRun(ctx context.Context, sessionID string, human messages.Message, workspace string, atts []runAttachment) (*Run, string, int, error) {
	// Dispatch precondition (design §4.5 / spec §3.5): an off-host run may
	// only queue when a live sandbox-capable executor exists — otherwise the
	// run would sit queued behind executors that cannot execute it sandboxed.
	if s.runsOffHost && !s.hasLiveExecutor() {
		return nil, sessionID, 0, errNoSandboxExecutor
	}
	sid := sessionID
	if sid == "" {
		sid = newSessionID()
	}
	if workspace == "" {
		workspace = s.workdir
	}
	// Workspace identity (Task 14): the run inherits the session's bound
	// sandbox workspace so the executor can route execution and the
	// per-workspace claim mutex holds. Sessions that predate the binding
	// plane backfill exactly once through the same allocate-or-bind API,
	// and the identity is written back to the session meta. A binding
	// failure fails the dispatch closed (503).
	wsID, err := s.resolveRunWorkspace(ctx, sid, workspace)
	if err != nil {
		return nil, sid, 0, err
	}
	// The queued run's context derives from the server lifecycle (rootCtx),
	// not the triggering request: a dispatched run must outlive its HTTP
	// request but still end at server shutdown. The request's tenant
	// identity is plain context data, so it crosses that seam (values only —
	// the liveness parent stays rootCtx): Enqueue under this context tags
	// the runs row with the originating tenant, and the worker restores the
	// tenant from the claimed row so its event writes land in the same
	// scope. Without it, tenant-authenticated runs default to the 'local'
	// tenant and their worker-side events become invisible to the tenant's
	// readers (RLS tenant_isolation).
	runCtx, runCancel := context.WithCancel(s.rootCtx)
	if tc, ok := tenancy.FromContext(ctx); ok && !tc.IsZero() {
		runCtx = tenancy.NewContext(runCtx, tc)
	}
	run := newRun(newRunID(), s.agent, runCtx, runCancel)
	thread := agent.NewThreadID()
	run.mu.Lock()
	run.thread = thread
	run.mu.Unlock()

	snap := runstate.RunSnapshot{
		Prompt:    human.Content,
		Workspace: workspace,
		SessionID: sid,
		ThreadID:  thread,
	}
	for _, a := range atts {
		snap.Attachments = append(snap.Attachments, runstate.Attachment{
			Name: a.Name, MimeType: a.MimeType, Data: a.Data,
		})
	}
	blob, err := runstate.EncodeSnapshot(snap)
	if err != nil {
		runCancel()
		return nil, sid, 0, err
	}
	s.log.Info().Str("run", run.id).Str("session", sid).Msg("run dispatched to queue")
	if err := s.ledger.Enqueue(runCtx, runstate.Run{
		RunID:          run.id,
		SessionID:      sid,
		ThreadID:       thread,
		ConfigSnapshot: blob,
		WorkspaceID:    wsID,
	}); err != nil {
		// The session constraint is the cross-instance admission gate; the
		// run-id collision is a process-wide outage signal.
		runCancel()
		if errors.Is(err, runstate.ErrActiveRun) {
			return nil, sid, -1, errQueueFull
		}
		return nil, sid, 0, err
	}
	// Wake the workers over the message plane (best-effort: the poll
	// fallback covers a missed notification). Nil plane = pure-PG posture.
	if s.msgplane != nil {
		s.msgplane.Notify(run.id)
	}
	// The session is busy from the client's point of view whether the run
	// executes here or on a worker; the worker's finish clears the row
	// (ClearIfRun is compare-and-clear, so it only lifts its own run).
	s.markSessionState(runCtx, sid, wocadb.SessionRunning, run.id)
	// The stub is never registered, so no cancel endpoint or onFinish hook
	// releases runCtx: without a watcher each dispatched run's WithCancel
	// child stays registered on rootCtx until shutdown.
	go s.cancelQueuedRunAtTerminal(runCtx, runCancel, run.id)
	return run, sid, 0, nil
}

// resolveRunWorkspace returns the sandbox workspace identity a dispatched
// run executes in: the session's recorded binding (the normal path — a
// session created under the binding plane already carries it), or — for
// sessions persisted before the binding plane existed — one allocate-or-
// bind call backfilled into the session meta so later runs inherit. Empty
// means the run carries no workspace identity (the personal posture: no
// tenant plane, no executor volume). Binding failures are errSandboxBinding.
func (s *Server) resolveRunWorkspace(ctx context.Context, sessionID, fallback string) (string, error) {
	if wsID := s.sessions.workspaceIDOf(sessionID); wsID != "" {
		return wsID, nil
	}
	tenant, endpoint, ok := s.bindingTarget(ctx)
	if !ok {
		return "", nil
	}
	// The source workspace is the session's recorded one (the canonical
	// value createSession bound against), falling back to the request's
	// workspace only for sessions with no metadata at all.
	src := s.sessions.workspaceOf(sessionID)
	if src == "" {
		src = fallback
	}
	if src == "" {
		return "", nil
	}
	wsID, err := s.bindWorkspace(ctx, endpoint, tenant, workspaceSourceKey(tenant, src))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errSandboxBinding, err)
	}
	s.sessions.setWorkspaceID(sessionID, wsID)
	return wsID, nil
}

// cancelQueuedRunAtTerminal releases a queue-dispatched run's context once
// its ledger row leaves the queued/running states. The row is the only
// terminal signal for an unregistered run; the watch polls at the SSE tail
// cadence and ends with runCtx itself (server shutdown or this cancel).
func (s *Server) cancelQueuedRunAtTerminal(ctx context.Context, cancel context.CancelFunc, runID string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(ledgerEventPoll):
		}
		row, ok, err := s.ledger.Row(ctx, runID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue // transient ledger failure: retry next tick
		}
		if !ok || (row.Status != runstate.StatusQueued && row.Status != runstate.StatusRunning) {
			cancel()
			return
		}
	}
}
