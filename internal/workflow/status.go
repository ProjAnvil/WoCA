package workflow

import (
	"sync"
)

// Event kinds and node states for the live run surface.
const (
	EvRunStarted = "run_started"
	EvNode       = "node"
	EvRunSettled = "run_settled"
	EvRunFailed  = "run_failed"

	NodeRunning = "running"
	NodeSettled = "settled"
	NodeSkipped = "skipped"
	NodeFailed  = "failed"
)

// Event is one run-lifecycle observation for live surfaces (the chat
// card). OnEvent receives them from the runner goroutine; a callback must
// not call back into Run.
type Event struct {
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Node      string `json:"node,omitempty"`
	NodeState string `json:"node_state,omitempty"`
	Detail    string `json:"detail,omitempty"`
	// Nodes rides run_started: the card's initial node list (all pending).
	Nodes []NodeStatus `json:"nodes,omitempty"`
}

// NodeStatus is one node's card row.
type NodeStatus struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
	State string `json:"state"`
}

// Snapshot is the card's whole state for one session's active (or last)
// workflow run.
type Snapshot struct {
	RunID   string       `json:"run_id"`
	Name    string       `json:"name"`
	State   string       `json:"state"` // running | settled | failed
	Nodes   []NodeStatus `json:"nodes"`
	Settled int          `json:"settled"`
	Total   int          `json:"total"`
	Report  string       `json:"report,omitempty"`
	Error   string       `json:"error,omitempty"`
}

// Statuses folds per-session workflow events into card snapshots. One
// workflow runs per session at a time (the tool is in-turn synchronous),
// so the latest run's snapshot is the session's snapshot. Process-local:
// the personal serve posture; the dispatched EE form defers.
type Statuses struct {
	mu        sync.Mutex
	bySession map[string]Snapshot
}

// NewStatuses returns an empty registry.
func NewStatuses() *Statuses {
	return &Statuses{bySession: map[string]Snapshot{}}
}

var activeStatuses = NewStatuses()

// ActiveStatuses is the process-wide registry the tool feeds and the
// serve endpoint reads.
func ActiveStatuses() *Statuses {
	return activeStatuses
}

// Fold applies one event to the session's snapshot.
func (s *Statuses) Fold(sessionID string, ev Event) {
	if s == nil || sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch ev.Kind {
	case EvRunStarted:
		snap := Snapshot{RunID: ev.RunID, Name: ev.Name, State: NodeRunning}
		snap.Nodes = append([]NodeStatus(nil), ev.Nodes...)
		for i := range snap.Nodes {
			if snap.Nodes[i].State == "" {
				snap.Nodes[i].State = "pending"
			}
		}
		snap.Total = len(snap.Nodes)
		s.bySession[sessionID] = snap
	case EvNode:
		snap, ok := s.bySession[sessionID]
		if !ok {
			return
		}
		for i := range snap.Nodes {
			if snap.Nodes[i].ID == ev.Node {
				snap.Nodes[i].State = ev.NodeState
			}
		}
		snap.Settled = 0
		for _, n := range snap.Nodes {
			if n.State == NodeSettled {
				snap.Settled++
			}
		}
		s.bySession[sessionID] = snap
	case EvRunSettled:
		if snap, ok := s.bySession[sessionID]; ok {
			snap.State = "settled"
			snap.Report = ev.Detail
			s.bySession[sessionID] = snap
		}
	case EvRunFailed:
		if snap, ok := s.bySession[sessionID]; ok {
			snap.State = "failed"
			snap.Error = ev.Detail
			s.bySession[sessionID] = snap
		}
	}
}

// Get returns the session's snapshot.
func (s *Statuses) Get(sessionID string) (Snapshot, bool) {
	if s == nil {
		return Snapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.bySession[sessionID]
	return snap, ok
}
