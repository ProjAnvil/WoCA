// runlease.go tracks and reconciles durable run leases: every started run
// records an owner lease, and the periodic reconciler re-queues runs whose
// owning instance died so another instance (or a woca-worker) takes over.

package server

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// runLease is the heartbeat cadence for externalized runs: extend the lease
// every leaseInterval while the run lives; a lease lost to the reconciler
// (another instance adopted the run) cancels the local execution.
const runLeaseDuration = 90 * time.Second

func (s *Server) trackRunLease(run *Run, sid string) {
	// Mirror every emitted event into run_events so another instance (or a
	// reconnect after this process dies) can replay the stream. The SSE id
	// and the ledger seq are the same number.
	run.mirror = func(ev Event) {
		payload, err := json.Marshal(ev.Data)
		if err != nil {
			payload = []byte(`{}`)
		}
		mctx := context.WithoutCancel(run.ctx)
		if err := s.ledger.PutEvent(mctx, run.id, ev.Seq, ev.Type, string(payload)); err != nil {
			s.log.Warn().Str("run", run.id).Int64("seq", ev.Seq).Err(err).Msg("run event mirror failed")
		}
	}
	interval := runLeaseDuration / 3
	stop := make(chan struct{})
	// Chain the ledger finish onto the terminal event exactly once.
	prev := run.onFinish
	finishOnce := sync.OnceFunc(func() {
		close(stop)
		if s.ledger != nil {
			_ = s.ledger.Finish(context.WithoutCancel(run.ctx), run.id, s.workerID, run.finishType())
		}
	})
	run.onFinish = func() {
		finishOnce()
		if prev != nil {
			prev()
		}
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-run.ctx.Done():
				return
			case <-ticker.C:
				if err := s.ledger.Heartbeat(context.WithoutCancel(run.ctx), run.id, s.workerID, runLeaseDuration); err != nil {
					// The lease was reaped (worker death from the ledger's
					// point of view) or handed to another worker: stop this
					// execution so the run is not double-run. Stamped
					// lease_lost so the persisted notice and done event say
					// why (no producer in the personal edition — it
					// configures no run ledger).
					s.log.Warn().Str("run", run.id).Str("session", sid).Err(err).Msg("run lease lost; cancelling local execution")
					run.cancelRun(StopReasonLeaseLost)
					return
				}
			}
		}
	}()
}

// reconcileRunLeases re-queues runs whose owning instance lost its lease
// (process death). Called periodically from ServeStarted when the run
// ledger is configured; the Phase 3 worker claims what lands back in the
// queue.
func (s *Server) reconcileRunLeases(ctx context.Context) error {
	if s.ledger == nil {
		return nil
	}
	_, err := s.ledger.ReapExpired(ctx)
	return err
}
