// sessions.go serves the session CRUD surface of the HTTP API: create
// (with workspace binding), list, get and delete — the drawer's data
// plane. The session store lives in session.go; the sidecars in
// sessionsidecar.go.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/platform/tenancy"
)

// bindTimeout bounds the allocate-or-bind call: the proxy is an internal
// network hop doing a few database reads — anything slower is an outage,
// and callers fail closed rather than wait out a slow request.
const bindTimeout = 10 * time.Second

// bindClient is the allocate-or-bind HTTP client (bounded, shared).
var bindClient = &http.Client{Timeout: bindTimeout}

// bindResponseLimit bounds the bind response body (two short strings plus
// state).
const bindResponseLimit = 4 << 10

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Workspace string `json:"workspace"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // body optional; empty workspace is fine
	ws := expandHomePath(req.Workspace)
	if ws == "" {
		ws = s.workdir
	}
	// EE sandbox plane (spec §3.2): an off-host session binds its workspace
	// to a sandbox workspace identity through the executor proxy's
	// allocate-or-bind API BEFORE anything persists — a failed allocation
	// fails the session closed (503, no fallback: an unbound session could
	// never run off-host). The personal edition (local tenant, no endpoint)
	// never enters this path.
	var wsID string
	if tenant, endpoint, ok := s.bindingTarget(r.Context()); ok {
		var err error
		wsID, err = s.bindWorkspace(r.Context(), endpoint, tenant, workspaceSourceKey(tenant, ws))
		if err != nil {
			// bindWorkspace logged the raw cause; the tenant sees the
			// sanitized message.
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}
	id := newSessionID()
	// Persist immediately (empty transcript + index meta): the sidebar lists
	// sessions from the persisted index, so an unpersisted session — and with
	// it a freshly added workspace group — would vanish on page refresh.
	// Before, the session first materialized when its initial run completed.
	_ = s.sessions.save(r.Context(), id, nil, ws)
	// recordMeta unconditionally: save() only records workspace-carrying
	// sessions (its guard keeps later saves from blanking a recorded
	// workspace), but the index is also the existence oracle for scheduled
	// tasks and the sidebar listing — a session created without a workspace
	// must land in it immediately, not after its first run.
	s.sessions.recordMeta(sessionMeta{
		ID:            id,
		Workspace:     ws,
		WorkspaceName: workspaceDisplayName(ws),
		UpdatedAt:     time.Now().Format(time.RFC3339),
	})
	if wsID != "" {
		s.sessions.setWorkspaceID(id, wsID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":     id,
		"workspace":      ws,
		"workspace_name": workspaceDisplayName(ws),
	})
}

// bindingTarget reports whether requests in this context allocate sandbox
// workspace bindings, and the tenant + executor-proxy endpoint to use: only
// the off-host EE posture with a live enabled backend (both the endpoint
// and the enabled-probe must agree — an endpoint wired without an enabled
// backend would bind sessions whose runs the sandbox gate then 403s), and
// only for non-local tenants (the personal edition has no tenant plane to
// scope a source key with, so it never binds).
func (s *Server) bindingTarget(ctx context.Context) (tenant, endpoint string, ok bool) {
	if !s.runsOffHost || s.sandboxEndpoint == nil {
		return "", "", false
	}
	tc, has := tenancy.FromContext(ctx)
	if !has || tc.TenantID == "" || tc.TenantID == "local" {
		return "", "", false
	}
	ep := s.sandboxEndpoint()
	if ep == "" || !s.sandboxEnabled() {
		return "", "", false
	}
	return tc.TenantID, ep, true
}

// workspaceSourceKey builds the allocate-or-bind lookup key: the tenant and
// the normalized absolute workspace path. Two sessions of one tenant on one
// directory converge on one sandbox workspace; different tenants never
// share one.
func workspaceSourceKey(tenantID, workspace string) string {
	abs := workspace
	if a, err := filepath.Abs(workspace); err == nil {
		abs = a
	}
	return tenantID + "|" + abs
}

// Tenant-facing binding errors: generic by design. Transport errors carry
// the proxy's internal URL, which never crosses to a remote tenant — the
// raw error is logged instead. The proxy's own refusal reasons (from its
// error envelope) are client-appropriate and pass through.
var (
	errBindingUnreachable = errors.New("workspace binding proxy unreachable")
	errBindingMalformed   = errors.New("workspace binding response malformed")
)

// bindWorkspace calls the executor proxy's allocate-or-bind endpoint
// (POST {endpoint}/internal/bindings, spec §3.2) and returns the stable
// sandbox workspace identity for sourceKey. Idempotent on the source key:
// concurrent callers converge on one identity. Errors are the caller's
// fail-closed signal — no local fallback identity exists — and safe to
// surface to a tenant (raw transport details stay in the log).
func (s *Server) bindWorkspace(ctx context.Context, endpoint, tenantID, sourceKey string) (string, error) {
	body, err := json.Marshal(map[string]string{"tenant_id": tenantID, "source_key": sourceKey})
	if err != nil {
		return "", errBindingMalformed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/internal/bindings", bytes.NewReader(body))
	if err != nil {
		s.log.Warn().Err(err).Msg("workspace binding request build failed")
		return "", errBindingUnreachable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := bindClient.Do(req)
	if err != nil {
		s.log.Warn().Err(err).Msg("workspace binding call failed")
		return "", errBindingUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		var errOut struct {
			Error string `json:"error"`
		}
		reason := ""
		if json.NewDecoder(io.LimitReader(resp.Body, bindResponseLimit)).Decode(&errOut) == nil && errOut.Error != "" {
			reason = errOut.Error
		}
		if reason == "" {
			reason = fmt.Sprintf("status %d", resp.StatusCode)
		}
		s.log.Warn().Str("reason", reason).Int("status", resp.StatusCode).Msg("workspace binding refused")
		return "", fmt.Errorf("workspace binding refused: %s", reason)
	}
	var out struct {
		WorkspaceID string `json:"workspace_id"`
		State       string `json:"state"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, bindResponseLimit)).Decode(&out); err != nil {
		s.log.Warn().Err(err).Msg("workspace binding response undecodable")
		return "", errBindingMalformed
	}
	if out.WorkspaceID == "" {
		s.log.Warn().Msg("workspace binding response carried no workspace id")
		return "", errBindingMalformed
	}
	if out.State != "" && out.State != "active" {
		s.log.Info().Str("workspace", out.WorkspaceID).Str("state", out.State).
			Msg("session bound to a non-active workspace (executor liveness gates runs, not the binding)")
	}
	return out.WorkspaceID, nil
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.sessions.list()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		list = []sessionSummary{}
	}
	// Decorate with the durable run state so a fresh page load (and other
	// processes sharing the database) can see busy sessions.
	states := s.state.Snapshot(r.Context())
	for i := range list {
		if st, ok := states[list[i].ID]; ok {
			list[i].RunStatus = st.Status
			list[i].RunID = st.RunID
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	msgs := s.sessions.load(r.Context(), id)
	if msgs == nil {
		msgs = []messages.Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "messages": msgs})
}

// sessionDeleteReport is the DELETE /api/sessions/{id} response (D2): what
// the release tore down, so the UI can confirm what was stopped. The
// BEFORE-delete warning comes from the activity snapshot (running items);
// this reports what the confirmed delete actually did.
type sessionDeleteReport struct {
	Deleted      bool `json:"deleted"`
	ShellsKilled int  `json:"shells_killed"`
	TasksStopped int  `json:"tasks_stopped"`
	CronsDeleted int  `json:"crons_deleted"`
	TodosDropped bool `json:"todos_dropped"`
}

// handleDeleteSession removes a session and releases its background work
// (D2): the transcript, goal and todo sidecars and the index entry go, and
// the agent seam stops the session's running shells and tasks (user
// attribution), deletes its scheduled prompts, drops its todos and queued
// notifications, and silences it forever — a late completion is refused
// instead of queued. The store tombstone additionally keeps the wake driver
// from ever starting a run for the session, even a completion racing this
// delete. Deleting an unknown id still succeeds — the client's goal is for
// the session to be gone.
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var rep agent.ReleaseReport
	if s.agent != nil {
		rep = s.agent.ReleaseSession(id)
		if obs := s.agent.Obs(); obs != nil {
			obs.Log("info", "session_release", map[string]any{
				"session":       id,
				"shells_killed": rep.ShellsKilled,
				"tasks_stopped": rep.TasksStopped,
				"crons_deleted": rep.CronsDeleted,
				"todos_dropped": rep.TodosDropped,
			})
		}
	}
	s.sessions.delete(r.Context(), id)
	s.forgetSessionState(r.Context(), id)
	s.forgetWakeState(id)
	s.log.Info().Str("session", id).
		Int("shells_killed", rep.ShellsKilled).
		Int("tasks_stopped", rep.TasksStopped).
		Int("crons_deleted", rep.CronsDeleted).
		Bool("todos_dropped", rep.TodosDropped).
		Msg("session deleted")
	writeJSON(w, http.StatusOK, sessionDeleteReport{
		Deleted:      true,
		ShellsKilled: rep.ShellsKilled,
		TasksStopped: rep.TasksStopped,
		CronsDeleted: rep.CronsDeleted,
		TodosDropped: rep.TodosDropped,
	})
}

// Errors of the EE workspace resolution chain (WorkspaceRoot set). Both are
// surfaced as 403: the caller is asking for a directory the sandbox posture
// will never serve.
var (
	// errNoBoundWorkspace: the request names no session with a bound sandbox
	// workspace — and the EE posture never falls back to host paths.
	errNoBoundWorkspace = errors.New("no session with a bound sandbox workspace")
	// errOutsideVolumeRoot: a resolved workspace escaped the executor volume
	// root (corrupted or legacy identity) — refused, never traversed.
	errOutsideVolumeRoot = errors.New("workspace path is outside the executor volume root")
)
