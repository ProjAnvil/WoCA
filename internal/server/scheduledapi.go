// Scheduled-task REST surface (design spec 2026-12-06): the always-mounted
// global CRUD the panel and other clients use. Unlike the session activity
// API this surface reads the shared scheduled_tasks table, not the live
// agent, so it works in dispatch forms too; deployments without the feature
// answer 501 from the handlers, never by omitting the route.
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/projanvil/woca/internal/cronexpr"
	"github.com/projanvil/woca/internal/platform/httpx"
	"github.com/projanvil/woca/internal/scheduled"
)

// scheduledTaskDTO is the wire shape. Keys are alphabetical and arrays are
// non-nil, matching the activity DTO conventions. Times are RFC3339 strings
// (empty when unset) — the panel renders them locale-side.
type scheduledTaskDTO struct {
	CreatedAt   string `json:"created_at"`
	DueAt       string `json:"due_at"`
	Enabled     bool   `json:"enabled"`
	ID          string `json:"id"`
	LastFiredAt string `json:"last_fired_at"`
	Name        string `json:"name"`
	NextFireAt  string `json:"next_fire_at"`
	Prompt      string `json:"prompt"`
	SessionID   string `json:"session_id"`
	Spec        string `json:"spec"`
}

func taskDTO(t scheduled.Task) scheduledTaskDTO {
	return scheduledTaskDTO{
		CreatedAt:   formatRFC3339(t.CreatedAt),
		DueAt:       formatRFC3339(t.DueAt),
		Enabled:     t.Enabled,
		ID:          t.ID,
		LastFiredAt: formatRFC3339(t.LastFiredAt),
		Name:        t.Name,
		NextFireAt:  formatRFC3339(t.NextFireAt),
		Prompt:      t.Prompt,
		SessionID:   t.SessionID,
		Spec:        t.Spec,
	}
}

func formatRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// scheduledUnavailable answers 501 for forms without the feature.
func (s *Server) scheduledUnavailable(w http.ResponseWriter) bool {
	if s.scheduled == nil {
		httpx.WriteCodedMsg(w, http.StatusNotImplemented, httpx.SegBusiness, httpx.CodeNotImplemented,
			"scheduled tasks are unavailable in this deployment")
		return true
	}
	return false
}

// badRequest / notFound / scheduledInternal are the surface's error
// shorthand, in the coded-envelope shape every /api error uses.
func badRequest(w http.ResponseWriter, msg string) {
	httpx.WriteCodedMsg(w, http.StatusBadRequest, httpx.SegBusiness, httpx.CodeInvalidRequest, msg)
}

func scheduledInternal(w http.ResponseWriter, msg string) {
	httpx.WriteCodedMsg(w, http.StatusInternalServerError, httpx.SegBusiness, httpx.CodeInternal, msg)
}

func notFound(w http.ResponseWriter, msg string) {
	httpx.WriteCodedMsg(w, http.StatusNotFound, httpx.SegBusiness, httpx.CodeNotFound, msg)
}

// decodeJSON reads one JSON body, answering the coded 400 on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		badRequest(w, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func (s *Server) handleListScheduledTasks(w http.ResponseWriter, r *http.Request) {
	if s.scheduledUnavailable(w) {
		return
	}
	tasks, err := s.scheduled.List(r.Context())
	if err != nil {
		scheduledInternal(w, "list scheduled tasks: "+err.Error())
		return
	}
	out := make([]scheduledTaskDTO, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, taskDTO(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out, "server_time": time.Now().UTC().Format(time.RFC3339)})
}

type createScheduledTaskRequest struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Prompt    string `json:"prompt"`
	Spec      string `json:"spec"`
	DueAt     string `json:"due_at"`
}

func (s *Server) handleCreateScheduledTask(w http.ResponseWriter, r *http.Request) {
	if s.scheduledUnavailable(w) {
		return
	}
	var req createScheduledTaskRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.SessionID == "" {
		badRequest(w, "session_id is required")
		return
	}
	if !s.sessionAlive(req.SessionID) {
		badRequest(w, "unknown session: "+req.SessionID)
		return
	}
	dueAt, err := parseScheduledDueAt(req.DueAt)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	spec := req.Spec
	if spec == "" && !dueAt.IsZero() {
		spec = cronexpr.SpecOnce
	}
	task, err := s.scheduled.Add(r.Context(), req.SessionID, req.Name, req.Prompt, spec, dueAt)
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"task": taskDTO(task)})
}

type updateScheduledTaskRequest struct {
	Name    string `json:"name"`
	Prompt  string `json:"prompt"`
	Spec    string `json:"spec"`
	DueAt   string `json:"due_at"`
	Enabled *bool  `json:"enabled"`
}

func (s *Server) handleUpdateScheduledTask(w http.ResponseWriter, r *http.Request) {
	if s.scheduledUnavailable(w) {
		return
	}
	id := r.PathValue("id")
	var req updateScheduledTaskRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Enabled != nil && req.isScheduleOnly() {
		task, err := s.scheduled.SetEnabled(r.Context(), id, *req.Enabled)
		if err != nil {
			s.writeScheduledError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"task": taskDTO(task)})
		return
	}
	task, err := s.scheduled.Get(r.Context(), id)
	if err != nil {
		s.writeScheduledError(w, err)
		return
	}
	name, prompt, spec, dueAt := task.Name, task.Prompt, task.Spec, task.DueAt
	if req.Name != "" {
		name = req.Name
	}
	if req.Prompt != "" {
		prompt = req.Prompt
	}
	if req.Spec != "" {
		spec = req.Spec
	}
	if req.DueAt != "" {
		parsed, err := parseScheduledDueAt(req.DueAt)
		if err != nil {
			badRequest(w, err.Error())
			return
		}
		dueAt = parsed
	}
	updated, err := s.scheduled.Update(r.Context(), id, name, prompt, spec, dueAt)
	if err != nil {
		s.writeScheduledError(w, err)
		return
	}
	if req.Enabled != nil && updated.Enabled != *req.Enabled {
		updated, err = s.scheduled.SetEnabled(r.Context(), id, *req.Enabled)
		if err != nil {
			s.writeScheduledError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": taskDTO(updated)})
}

func (req updateScheduledTaskRequest) isScheduleOnly() bool {
	return req.Name == "" && req.Prompt == "" && req.Spec == "" && req.DueAt == ""
}

func (s *Server) handleDeleteScheduledTask(w http.ResponseWriter, r *http.Request) {
	if s.scheduledUnavailable(w) {
		return
	}
	if err := s.scheduled.Delete(r.Context(), r.PathValue("id")); err != nil {
		s.writeScheduledError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeScheduledError(w http.ResponseWriter, err error) {
	if errors.Is(err, scheduled.ErrNotFound) {
		notFound(w, "no such scheduled task")
		return
	}
	badRequest(w, err.Error())
}

func parseScheduledDueAt(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, errors.New("due_at must be RFC3339")
	}
	return t, nil
}
