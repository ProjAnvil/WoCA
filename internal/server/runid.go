// runid.go mints the identifiers of the run plane: session ids, run ids
// and worker ids. Run ids are unique across processes so ledger rows and
// SSE streams correlate across restarts.

package server

import (
	"fmt"
	"os"
	"time"

	"github.com/projanvil/woca/internal/session"
)

// newSessionID returns a unique, restart-safe session identifier (the shared
// mint in internal/session — the TUI sidebar mints the same shape).
func newSessionID() string {
	return session.NewID()
}

// newRunID mints a run id unique across processes: the shared run ledger
// keys runs by run_id (Phase 2), and a bare per-process counter collides
// with rows left by previous instances — an enterprise restart used to
// fail its very first run on the stale primary key.
func newRunID() string {
	return fmt.Sprintf("run-%x-%d", time.Now().UnixNano(), runSeq.Add(1))
}

// newWorkerID mints this server instance's lease identity for the run
// ledger (owner of runs it executes; the reconciler re-queues runs whose
// lease expires).
func newWorkerID() string {
	return fmt.Sprintf("srv-%s-%d", shortHost(), os.Getpid())
}
