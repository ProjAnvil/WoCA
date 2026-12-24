// Package a2a is the host-side assembly of the A2A side-agent surface: the
// in-process executor that turns A2A task semantics into engine wake runs,
// the workspace registry that derives discovery cards, and the agent tools
// (list_agents / get_agent_card / delegate) injected through a late-bound
// slot. The semantics layer — the task state machine and the wire protocol
// — lives in engine/a2a; this package owns the woca-specific implementation
// (design spec docs/superpowers/specs/2026-12-22-a2a-side-agents-design.md
// §3.D2).

package a2a

import "context"

// Host is the seam the serving app implements: everything the in-process
// executor and the tools need from the app that owns sessions, queues and
// run state. The Server (internal/server) is the implementation; keeping the
// interface here lets the assembly layer stay decoupled from server types.
type Host interface {
	// Workspaces lists known workspace paths (the discovery universe).
	Workspaces() []string
	// WorkspaceName returns the display name for a workspace path.
	WorkspaceName(ws string) string
	// WorkspaceOfSession maps a session to its workspace path ("" unknown).
	// The delegate tool uses it to identify the calling workspace.
	WorkspaceOfSession(sessionID string) string
	// EnsureSideSession returns the side session for one delegation context
	// in the target workspace, creating it when absent. created reports
	// whether a new session was persisted — the drawer broadcast fires only
	// then.
	EnsureSideSession(ctx context.Context, workspace, contextID, caller, title string) (sessionID string, created bool, err error)
	// QueueDelegation queues the a2a-task notification for the target
	// session's queue; the wake driver starts the run.
	QueueDelegation(sessionID, caller, message string)
	// SessionStatus reports the session's durable run state: "running",
	// "awaiting" or "" (idle).
	SessionStatus(ctx context.Context, sessionID string) string
	// LastReply returns the session's last assistant text ("" when none).
	LastReply(ctx context.Context, sessionID string) string
	// CancelSessionRun cancels the session's active run, best effort: a
	// finished or absent run is a no-op.
	CancelSessionRun(sessionID string)
}
