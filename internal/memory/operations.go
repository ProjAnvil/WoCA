package memory

import (
	"context"
)

// Operation is one structured operation record: what the agent did to which
// workspace resources (LadyM v0.7.0 resource slots). Action is normalized by
// the engine onto its canonical vocabulary (read/write/…/refactor/…).
type Operation struct {
	Resources []string
	Action    string
	Summary   string
	Outcome   string
}

// OperationHit is one recall_ops result: an episode linked to the queried
// resource through the L4 operates_on graph, ACT-R ranked.
type OperationHit struct {
	ID      string
	Action  string
	Summary string
	Outcome string
	Score   float64
}

// OperationEngine is the recall_ops capability (LadyM v0.7.0): structured
// operation records answering "how did I last operate on X?". This is a
// capability interface, not part of Engine: the embedded ladym engine
// implements it; the remote data-plane has no HTTP route for operations, so
// enterprise deployments type-assert and find the feature off.
type OperationEngine interface {
	// RecordOperation stores one structured operation episode and links it
	// to workspace L2 resource entities. Best-effort callers treat errors
	// as dropped records.
	RecordOperation(ctx context.Context, workspace string, op Operation) (string, error)
	// RecallOperations queries episodes by resource (file path, symbol,
	// service name — anything the engine's resource registry resolves).
	// An unresolvable resource degrades to empty hits, not an error.
	RecallOperations(ctx context.Context, workspace, resource string, topK int) ([]OperationHit, error)
}
