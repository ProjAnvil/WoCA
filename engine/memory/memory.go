// Package memory is the harness's memory subsystem. The Engine interface
// is the surface consumed by the agent loop, the console, and the web API;
// implementations ship separately (the process-lifetime InMemory here, the
// LadyM engines under ladym/), and a nil Engine means the memory subsystem
// is disabled.

package memory

import "context"

// Hit is one memory item on the read path (recall, search, list).
type Hit struct {
	ID        string   `json:"id"`
	Layer     string   `json:"layer"`
	Type      string   `json:"type"`
	Summary   string   `json:"summary"`
	Content   string   `json:"content"`
	Source    string   `json:"source"`
	Tags      []string `json:"tags"`
	Score     float64  `json:"score,omitempty"`
	UpdatedAt float64  `json:"updated_at"`
}

// Stats summarizes one workspace's memory.
type Stats struct {
	Total  int            `json:"total"`
	Layers map[string]int `json:"layers"`
}

// Engine is the memory subsystem: the single memory surface the harness
// consumes. Two content kinds flow through it — durable facts (Remember)
// and episodic events (RecordEvent) that a Consolidate cycle may distill
// into facts; layer names are the implementation's own vocabulary (Hit.Layer
// reports them, List filters by them). Reads and writes are
// workspace-scoped wherever a workspace is passed; Forget is id-addressed
// and therefore global across workspaces. Implementations must be safe for
// concurrent use.
type Engine interface {
	// Recall retrieves memories relevant to a natural-language query.
	// Heuristic retrieval — no LLM call is expected on this path.
	Recall(ctx context.Context, query, workspace string, topK int) ([]Hit, error)
	// SearchCode searches indexed code symbols.
	SearchCode(ctx context.Context, query, workspace string, topK int) ([]Hit, error)
	// Remember stores a semantic fact. An empty id with a nil error is a
	// legal return: the implementation's duplicate/noise gate dropped the
	// content and nothing was persisted — callers do not retry.
	Remember(ctx context.Context, workspace, content string, tags []string, source string) (string, error)
	// RecordEvent stores one episodic event (what the agent did, saw, and
	// how it turned out) — the raw material a Consolidate pass distills.
	RecordEvent(ctx context.Context, workspace, agentName, action, observation, outcome string) error
	// List returns recent memories newest-first (layer may be "" for all).
	List(ctx context.Context, workspace, layer string, limit, offset int) ([]Hit, error)
	// Forget deletes one memory by id.
	Forget(ctx context.Context, id string) error
	// Stats counts memories per layer for one workspace.
	Stats(ctx context.Context, workspace string) (*Stats, error)
	// IndexCode (re)indexes a source root into code memories; returns a report.
	IndexCode(ctx context.Context, root, workspace string, force bool) (string, error)
	// Consolidate runs one background distillation cycle over stored
	// events (promoting event-derived knowledge into durable facts, in
	// whatever form the implementation keeps); since bounds the scan to
	// events created at or after that unix time (0 = full backfill).
	// Returns a human-readable report.
	Consolidate(ctx context.Context, workspace string, since float64) (string, error)
	// Description names the engine for /memory stats output.
	Description() string
	// Close releases the underlying store.
	Close() error
}
