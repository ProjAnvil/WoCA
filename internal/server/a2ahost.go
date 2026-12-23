package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/machinetag"
)

// The A2A host surface: the Server-side implementation of the seam
// internal/a2a.Host declares. The in-process executor (the delegate tool
// and, later, the loopback wire face) calls these to create side sessions,
// queue delegations and observe outcomes; the methods stay on Server
// because it owns the session store, the input queue and the run state.
// The interface is satisfied structurally — this file never imports
// internal/a2a, keeping the dependency one-way (assembly wires the two).

// a2aTag is the queue notification tag for delegations: the bare name the
// queue's Format wraps (<a2a-task>), derived from the machinetag producer
// constant so the vocabulary has one source.
var a2aTag = strings.TrimPrefix(machinetag.A2ATask, "<")

// Workspaces lists the distinct workspace paths recorded in the session
// index — the discovery universe.
func (s *Server) Workspaces() []string {
	return s.sessions.workspaces()
}

// WorkspaceName returns a workspace's display name.
func (s *Server) WorkspaceName(ws string) string {
	if ws == "" {
		return ""
	}
	return workspaceDisplayName(ws)
}

// WorkspaceOfSession maps a session to its workspace path.
func (s *Server) WorkspaceOfSession(sessionID string) string {
	return s.sessions.workspaceOf(sessionID)
}

// EnsureSideSession returns the side session pinned to a delegation
// context, creating it when absent. created reports a new session: the
// session_created broadcast fires only then, so re-delegations in one
// context stay quiet.
func (s *Server) EnsureSideSession(ctx context.Context, workspace, contextID, caller, title string) (string, bool, error) {
	if contextID == "" {
		return "", false, errA2AEmptyContext
	}
	if sid := s.sessions.findByA2AContext(contextID); sid != "" && !s.sessions.isDeleted(sid) {
		return sid, false, nil
	}
	id := newSessionID()
	// Same persistence contract as handleCreateSession: empty transcript +
	// index meta up front, so the drawer (whose existence oracle is the
	// index) lists the session immediately.
	_ = s.sessions.save(ctx, id, nil, workspace)
	s.sessions.recordMeta(sessionMeta{
		ID:            id,
		Workspace:     workspace,
		WorkspaceName: workspaceDisplayName(workspace),
		UpdatedAt:     time.Now().Format(time.RFC3339),
		Title:         title,
		Origin:        "a2a",
		A2AContext:    contextID,
	})
	s.broadcastSessionCreated(id)
	return id, true, nil
}

// QueueDelegation queues the tagged notification for the target session;
// the wake driver drains it into a run (trigger a2a-task).
func (s *Server) QueueDelegation(sessionID, caller, message string) {
	if s.agent == nil {
		return
	}
	s.agent.QueueNotificationFor(sessionID, a2aTag, delegationText(caller, message))
}

// SessionStatus reports the session's durable run state ("running",
// "awaiting" or "").
func (s *Server) SessionStatus(ctx context.Context, sessionID string) string {
	if row, ok := s.state.Snapshot(ctx)[sessionID]; ok {
		return row.Status
	}
	return ""
}

// LastReply returns the session's last non-empty assistant text.
func (s *Server) LastReply(ctx context.Context, sessionID string) string {
	msgs := s.sessions.load(ctx, sessionID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == messages.RoleAI && strings.TrimSpace(msgs[i].Content) != "" {
			return msgs[i].Content
		}
	}
	return ""
}

// CancelSessionRun cancels the session's active run, best effort.
func (s *Server) CancelSessionRun(sessionID string) {
	row, ok := s.state.Snapshot(context.Background())[sessionID]
	if !ok || row.RunID == "" {
		return
	}
	if run := s.lookupRun(row.RunID); run != nil {
		run.cancelRun(StopReasonUser)
	}
}

// broadcastSessionCreated announces a programmatically created session on
// the global stream with its full summary, so the drawer inserts it without
// a refetch.
func (s *Server) broadcastSessionCreated(id string) {
	summaries, err := s.sessions.list()
	if err != nil {
		return
	}
	for _, sum := range summaries {
		if sum.ID != id {
			continue
		}
		if _, err := s.hub.Publish(context.Background(), sessionStateTopic, Event{
			Type: EventSessionCreated,
			Data: sum,
		}); err != nil {
			s.log.Debug().Err(err).Str("session", id).Msg("session_created publish failed")
		}
		return
	}
}

// delegationText renders the queued notification body: caller attribution
// plus the task itself. The queue's Format adds the <a2a-task> wrapper.
func delegationText(caller, message string) string {
	if caller == "" {
		caller = "another workspace's agent"
	}
	return "A2A delegation from " + caller + ":\n" + strings.TrimSpace(message)
}

// errA2AEmptyContext guards the context pinning invariant.
var errA2AEmptyContext = errors.New("a2a: delegation context is empty")
