package memory

import (
	"context"
)

// Operation is one structured operation record: what the agent did to
// which workspace resources. Action is normalized by the engine onto its
// canonical vocabulary (read/write/…/refactor/…).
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

// OperationEngine is the optional structured-operations capability:
// operation records answering "how did I last operate on X?". This is a
// capability interface, not part of Engine — consumers type-assert, and an
// implementation without the capability simply does not carry it (the
// remote LadyM data-plane has no HTTP route for operations, for instance).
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
