package server

import (
	"strings"
	"testing"
)

// Given 1000 generated ids (run ids must be process-unique — the shared
// run ledger keys rows by run_id and per-process counters collide with rows
// left by previous instances),
// When each id is minted,
// Then every id keeps the "run-" prefix and no duplicate ever appears.
func TestRunIDsAreProcessUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := newRunID()
		if !strings.HasPrefix(id, "run-") {
			t.Fatalf("id %q lost the run- prefix", id)
		}
		if seen[id] {
			t.Fatalf("duplicate run id %q", id)
		}
		seen[id] = true
	}
}
