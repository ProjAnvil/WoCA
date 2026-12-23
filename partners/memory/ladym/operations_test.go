package ladym

import (
	"testing"

	"github.com/projanvil/woca/engine/memory"
)

// The memory.OperationEngine capability is the recall_ops surface (LadyM v0.7.0):
// structured operation records (resources + normalized action) that answer
// "how did I last operate on X?". Implemented by the embedded engine only —
// the remote engine has no HTTP route for it.

// Given one recorded operation against a file resource, When operations
// are recalled for that resource, Then the hit carries the recorded
// action, the recorded outcome, and a non-empty summary.
func TestRecordAndRecallOperations(t *testing.T) {
	eng := newEngine(t)
	ctx := t.Context()

	var ops memory.OperationEngine = eng
	id, err := ops.RecordOperation(ctx, "", memory.Operation{
		Action:    "refactor",
		Resources: []string{"internal/memory/ladym.go"},
		Summary:   "Q: refactor the engine wrapper\nA: dropped the global lock",
		Outcome:   "success",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("RecordOperation returned empty id")
	}

	hits, err := ops.RecallOperations(ctx, "", "internal/memory/ladym.go", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("RecallOperations found nothing for the recorded resource")
	}
	if hits[0].Action != "refactor" {
		t.Fatalf("hit action = %q, want refactor", hits[0].Action)
	}
	if hits[0].Outcome != "success" {
		t.Fatalf("hit outcome = %q, want success", hits[0].Outcome)
	}
	if hits[0].Summary == "" {
		t.Fatal("hit summary is empty")
	}
}

// Given a recall with an empty resource, When RecallOperations runs, Then
// it rejects the call with an error.
func TestRecallOperationsRequiresResource(t *testing.T) {
	eng := newEngine(t)
	var ops memory.OperationEngine = eng
	if _, err := ops.RecallOperations(t.Context(), "", "", 5); err == nil {
		t.Fatal("an empty resource must be rejected")
	}
}

// Given a resource that was never recorded, When RecallOperations runs,
// Then it degrades to empty hits without error.
func TestRecallOperationsUnknownResourceDegrades(t *testing.T) {
	eng := newEngine(t)
	var ops memory.OperationEngine = eng
	hits, err := ops.RecallOperations(t.Context(), "", "file-that-never-was.txt", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("an unknown resource must degrade to empty hits, got %+v", hits)
	}
}
