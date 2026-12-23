package a2a

import (
	"context"
	"iter"
)

// TaskRequest is one delegation toward an executor. ContextID is empty for a
// new conversation; the executor mints one and returns it on the first event.
type TaskRequest struct {
	// ContextID continues an existing conversation, empty starts a new one.
	ContextID string `json:"contextId,omitempty"`
	// Caller identifies the delegating agent (e.g. "workspace:/srv/app").
	Caller string `json:"caller,omitempty"`
	// Message is the delegation payload. v1: plain text.
	Message string `json:"message"`
	// Metadata carries optional request annotations.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// TaskEvent is one observation on a task: either a state snapshot or a
// streaming delta. Terminal snapshots end the sequence.
type TaskEvent struct {
	// Task is the current snapshot. State transitions arrive as snapshots.
	Task Task `json:"task"`
	// Delta carries an incremental text fragment between snapshots,
	// empty for pure state events.
	Delta string `json:"delta,omitempty"`
}

// Executor is the seam between A2A task semantics and whatever executes them.
// The in-process executor (host assembly, sessions via the engine) and the
// wire executor (server side of NewJSONRPCServer) implement this one
// interface: the state machine is defined here once.
//
// Implementations must honor:
//   - a minted ContextID on the first event when the request carried none;
//   - cancellation propagation from ctx to the underlying run;
//   - suspension as TaskInputRequired snapshots (built via
//     InputRequiredTask), with the pending asks recoverable by the caller;
//   - exactly one terminal event before the sequence ends.
type Executor interface {
	// Handle runs a delegation and yields task events until a terminal
	// snapshot. An error before the first event means the request was
	// refused (no task was created).
	Handle(ctx context.Context, req *TaskRequest) iter.Seq2[TaskEvent, error]
	// Cancel stops a running task. The returned sequence should carry the
	// canceled terminal snapshot, or end if the task already finished.
	Cancel(ctx context.Context, taskID string) iter.Seq2[TaskEvent, error]
}
