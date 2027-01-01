// workflowapi.go serves GET /api/sessions/{id}/workflow: the live (or
// last) workflow run snapshot for the session's chat card. The WorkflowRun
// tool folds the run's events into the registry the moment they happen;
// the card polls this endpoint while its tool call is in flight (the
// AppCard polling idiom — no SSE contract change).
package server

import (
	"net/http"

	"github.com/projanvil/woca/internal/workflow"
)

func (s *Server) handleSessionWorkflow(w http.ResponseWriter, r *http.Request) {
	snap, ok := workflow.ActiveStatuses().Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "no workflow run for this session")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}
