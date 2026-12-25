// queueapi.go serves the session queue surface of the HTTP API: the
// snapshot of one session's pending mid-turn input (what the next drain
// would deliver) and the actions over it — reorder and remove, addressed by
// the stable item IDs the snapshot carries. The queue mechanics live in the
// agent (engine/agent/queue_delegate.go); this file only translates HTTP to
// them and keeps every mutation server-authoritative under the buffer's
// lock: a raced drain answers 409 (refresh), never a guess.

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/projanvil/woca/engine/agent/queue"
	"github.com/projanvil/woca/internal/platform/httpx"
)

// queueItem is one pending input in the session-queue snapshot: the stable
// id the actions address, and the text the item carries. Fields are declared
// in JSON-key alphabetical order (file convention).
type queueItem struct {
	ID   uint64 `json:"id"`
	Text string `json:"text"`
}

// writeQueueSnapshot answers with the session's fresh queue snapshot: the
// items a run in sid would drain, in delivery order. The slice is always
// non-nil so JSON renders [] instead of null (the activity snapshot's array
// contract), and an unknown session simply reads as the empty queue — the
// same posture as GET /api/sessions/{id}.
func (s *Server) writeQueueSnapshot(w http.ResponseWriter, sid string) {
	items := s.agent.QueuedInputsFor(sid)
	out := make([]queueItem, 0, len(items))
	for _, it := range items {
		out = append(out, queueItem{ID: it.ID, Text: it.Text})
	}
	writeJSON(w, http.StatusOK, out)
}

// requireQueueAgent answers 503 when no agent is wired (tests, embedders);
// every queue handler dereferences s.agent.
func (s *Server) requireQueueAgent(w http.ResponseWriter) bool {
	if s.agent == nil {
		writeError(w, http.StatusServiceUnavailable, "agent is not available")
		return false
	}
	return true
}

// handleSessionQueue serves GET /api/sessions/{id}/queue: the session's
// pending mid-turn input in delivery order — the unscoped items plus the
// session's own, exactly what its next drain would take. The queue lives
// with the agent, so an empty snapshot means "nothing queued", whether the
// session ever ran or not.
func (s *Server) handleSessionQueue(w http.ResponseWriter, r *http.Request) {
	if !s.requireQueueAgent(w) {
		return
	}
	s.writeQueueSnapshot(w, r.PathValue("id"))
}

// handleSessionQueueReorder serves POST /api/sessions/{id}/queue/reorder
// with body {ids: []}: the ids must be exactly the session's visible items
// (one each), and the queue rearranges them into that order for the next
// drain. A raced drain or concurrent mutation answers 409 S-B-0202 — the
// client refreshes the snapshot and picks again; the server never guesses
// the mapping. Success answers with the fresh snapshot.
func (s *Server) handleSessionQueueReorder(w http.ResponseWriter, r *http.Request) {
	if !s.requireQueueAgent(w) {
		return
	}
	sid := r.PathValue("id")
	var req struct {
		IDs []uint64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.agent.ReorderQueuedInputsFor(sid, req.IDs); err != nil {
		if errors.Is(err, queue.ErrQueueChanged) {
			httpx.WriteCodedMsg(w, http.StatusConflict, httpx.SegBusiness, httpx.CodeQueueChanged,
				"queued inputs changed; refresh the session queue and retry")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.auditEvent(r, "queue_reorder", sid)
	s.writeQueueSnapshot(w, sid)
}

// handleSessionQueueRemove serves DELETE /api/sessions/{id}/queue/{qid}:
// one pending input, addressed by its stable id. A missing, foreign or
// malformed id answers 404/400 — an id scoped to another session is
// indistinguishable from an unknown one (no existence oracle across
// sessions). Success answers with the fresh snapshot.
func (s *Server) handleSessionQueueRemove(w http.ResponseWriter, r *http.Request) {
	if !s.requireQueueAgent(w) {
		return
	}
	qid, err := strconv.ParseUint(r.PathValue("qid"), 10, 64)
	if err != nil {
		httpx.WriteCodedMsg(w, http.StatusBadRequest, httpx.SegBusiness, httpx.CodeInvalidRequest,
			"queue id must be a non-negative integer")
		return
	}
	sid := r.PathValue("id")
	if !s.agent.RemoveQueuedInputFor(sid, qid) {
		httpx.WriteCodedMsg(w, http.StatusNotFound, httpx.SegBusiness, httpx.CodeNotFound,
			"no such queued input in this session")
		return
	}
	s.auditEvent(r, "queue_remove", sid)
	s.writeQueueSnapshot(w, sid)
}
