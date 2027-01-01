// runapi.go serves the run surface of the HTTP API: create/answer/cancel,
// stats, the /btw side channel, queued input, and the ledger-backed event
// replay for runs whose events live in the shared run_events table. The
// run engine itself (Run type, streaming, admission, queueing) lives in
// run.go and runs.go.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/internal/platform/httpx"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/workflow"
)

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	// Dynamic off-host gate (design §10.2 M-3): an off-host deployment
	// without a live enabled sandbox backend fails closed — run creation
	// would land un-sandboxed tool execution somewhere.
	if s.runsOffHost && !s.sandboxEnabled() {
		http.Error(w, "sandbox execution is not available (no enabled sandbox backend)", http.StatusForbidden)
		return
	}
	var req struct {
		SessionID   string          `json:"session_id"`
		Prompt      string          `json:"prompt"`
		Workspace   string          `json:"workspace"`
		Attachments []runAttachment `json:"attachments"`
		Comments    []runComment    `json:"comments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	// /workflow <objective>: the slash form's web path — rewrite into the
	// binding trigger the console command submits (same ObjectivePrompt).
	if rest, ok := strings.CutPrefix(strings.TrimSpace(req.Prompt), "/workflow "); ok {
		if objective := strings.TrimSpace(rest); objective != "" {
			req.Prompt = workflow.ObjectivePrompt(objective)
		}
	}

	human, err := humanMessage(buildPrompt(req.Prompt, req.Comments), req.Attachments)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// The harness commands — file-level undo/redo and context compaction —
	// execute against the harness directly (no model turn), exactly like the
	// TUI's /undo, /redo and /compact. The command resolves the session's
	// workspace so undo touches only that session's edits (see
	// tools.FileHistory). The command run goes through the session admission
	// gate (T7): its file revert or history rewrite AND its transcript append
	// order against the session's other runs — see startCommandRun.
	var command func(context.Context, []messages.Message) ([]messages.Message, string)
	if len(req.Attachments) == 0 {
		switch strings.TrimSpace(req.Prompt) {
		case "/undo", "/redo":
			redo := req.Prompt == "/redo"
			command = func(ctx context.Context, history []messages.Message) ([]messages.Message, string) {
				var output string
				var cerr error
				if redo {
					output, cerr = s.agent.RedoFiles(ctx)
				} else {
					output, cerr = s.agent.UndoFiles(ctx)
				}
				if cerr != nil {
					output = "Error: " + cerr.Error()
				}
				undoN, redoN := s.agent.FileHistoryCounts(ctx)
				return history, fmt.Sprintf("%s (%d undoable, %d redoable steps left)", output, undoN, redoN)
			}
		}
		// /compact may carry free-text instructions after the command word
		// ("/compact keep the API work"): they focus the summarizer. The
		// attachments gate above covers the instruction form exactly as it
		// covers the bare one.
		if instructions, ok := parseCompactPrompt(req.Prompt); ok {
			command = func(ctx context.Context, history []messages.Message) ([]messages.Message, string) {
				return s.compactSession(ctx, history, instructions)
			}
		}
	}
	if command != nil {
		run, sessionID, pos, err := s.startCommandRun(r.Context(), req.SessionID, human, req.Workspace, command)
		if err == errQueueFull {
			httpx.WriteCodedMsg(w, http.StatusConflict, httpx.SegBusiness, httpx.CodeQueueFull, errQueueFull.Error())
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		state := "running"
		if pos > 0 {
			state = "queued"
		}
		writeJSON(w, http.StatusOK, map[string]any{"run_id": run.ID(), "session_id": sessionID, "state": state, "queue_position": pos})
		return
	}

	s.auditEvent(r, "run_create", req.SessionID)
	run, sid, pos, err := s.startRun(r.Context(), req.SessionID, human, req.Workspace, req.Attachments)
	if err == errQueueFull {
		httpx.WriteCodedMsg(w, http.StatusConflict, httpx.SegBusiness, httpx.CodeQueueFull, errQueueFull.Error())
		return
	}
	if errors.Is(err, errNoSandboxExecutor) || errors.Is(err, errSandboxBinding) {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// User-initiated run: the session's auto-wake budget restarts here (the
	// chain counter and any stall from a failed wake start reset with it).
	s.resetWakeChain(sid)
	state := "running"
	if pos > 0 {
		state = "queued"
	}
	writeJSON(w, http.StatusOK, map[string]any{"run_id": run.ID(), "session_id": sid, "state": state, "queue_position": pos})
}

func (s *Server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	run := s.lookupRun(r.PathValue("id"))
	if run == nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := run.answer(body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	run := s.lookupRun(r.PathValue("id"))
	if run == nil {
		http.NotFound(w, r)
		return
	}
	run.cancelRun(StopReasonUser)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleStats reports runtime concurrency counters for threshold tuning.
func (s *Server) handleStats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	notDone := 0
	var dropped int64
	for _, run := range s.runs {
		if !run.isDone() {
			notDone++
		}
		dropped += run.droppedCount()
	}
	s.mu.Unlock()
	queued, depths := s.admission.stats()
	// queued runs are registered but not finished; exclude them from active
	active := max(notDone-queued, 0)
	lspActive, lspBroken := 0, 0
	teammates, background := 0, 0
	if s.agent != nil {
		lspActive, lspBroken = s.agent.LSPStats()
		teammates = s.agent.ActiveTeammateCount()
		background = s.agent.RunningTaskCount()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_runs":          active,
		"queued_runs":          queued,
		"session_queue_depths": depths,
		"teammates":            teammates,
		"background_tasks":     background,
		"sse_dropped":          dropped,
		"lsp":                  map[string]any{"active": lspActive, "broken": lspBroken},
	})
}

// handleBtwRun starts a side-question run ("/btw"): the same agent and
// session history answer the question, but the exchange is never persisted
// to the session transcript — the main conversation context stays clean.
// It streams over the regular run SSE endpoint and never touches the
// session run-state map, so the sidebar badge ignores it.
func (s *Server) handleBtwRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prompt    string `json:"prompt"`
		Workspace string `json:"workspace"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	s.auditEvent(r, "run_btw", r.PathValue("id"))
	human := messages.Human(req.Prompt)
	run, sid, _, history, err := s.newRegisteredRun(r.Context(), r.PathValue("id"), req.Workspace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	run.emit(Event{Type: EventRunStarted, Data: map[string]any{}})
	run.start(append(history, human), func(final []messages.Message) {
		// Deliberately not persisted: /btw never enters the transcript.
		_ = final
	})
	writeJSON(w, http.StatusOK, map[string]any{"run_id": run.ID(), "session_id": sid})
}

// handleQueueInput buffers user input submitted while a run is in flight;
// the agent attaches it after the current tool round's results. The steer
// is scoped to the run's session: it rides that session's runs only — an
// unscoped item would be visibility-drained by ANY session's tool round
// (leaking the user's input into another session's transcript) and could
// be discarded by another session's release/wake paths.
func (s *Server) handleQueueInput(w http.ResponseWriter, r *http.Request) {
	run := s.lookupRun(r.PathValue("id"))
	if run == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	sid := run.Session()
	s.agent.QueueInputFor(sid, req.Text)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": s.agent.QueuedInputCountFor(sid)})
}

// serveLedgerRunEvents streams a foreign run's events from the run ledger:
// replay from the Last-Event-ID cursor, then poll for live events until the
// terminal one arrives. It reports false when the run is unknown (→ 404).
func (s *Server) serveLedgerRunEvents(w http.ResponseWriter, r *http.Request) bool {
	runID := r.PathValue("id")
	ctx := r.Context()
	row, ok, err := s.ledger.Row(ctx, runID)
	if err != nil {
		http.Error(w, "run ledger unavailable", http.StatusInternalServerError)
		return true
	}
	if !ok {
		return false
	}
	// Headers before the probe flush (same invariant as handleEvents: the
	// flush commits the response head, so the stream's content-type must
	// already be set).
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher := http.NewResponseController(w)
	if err := flusher.Flush(); err != nil {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return true
	}
	// Always emit an initial frame: the relay tunnel's streamRecorder
	// commits response headers at the first Write (design §6.3), so a
	// foreign run idling in the poll loop must still write — an SSE
	// comment is a no-op for EventSource but establishes the stream (and
	// arms the heartbeat).
	fmt.Fprint(w, ": connected\n\n")
	_ = flusher.Flush()

	sinceSeq, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	terminal := row.Status != runstate.StatusQueued && row.Status != runstate.StatusRunning
	for {
		events, err := s.ledger.Replay(ctx, runID, sinceSeq, 500)
		if err != nil {
			// The stream dies loudly; the client's resync path reloads.
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", EventResync, `{"reason":"ledger_unavailable"}`)
			_ = flusher.Flush() // best-effort: a dead client surfaces on the next write or ctx.Done
			return true
		}
		done := false
		for _, ev := range events {
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Kind, ev.Payload)
			sinceSeq = ev.Seq
			if ev.Kind == EventDone || ev.Kind == EventError {
				done = true
			}
		}
		if len(events) > 0 {
			_ = flusher.Flush() // best-effort: a dead client surfaces on the next write or ctx.Done
		}
		if done {
			return true
		}
		if terminal {
			// The row ended without a mirrored terminal event (mirror gap):
			// tell the client to resync rather than hang.
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", EventResync, `{"reason":"terminal_without_event"}`)
			_ = flusher.Flush() // best-effort: a dead client surfaces on the next write or ctx.Done
			return true
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(ledgerEventPoll):
			// Re-check the row so a terminal transition ends the stream.
			row, ok, err = s.ledger.Row(ctx, runID)
			if err != nil || !ok {
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", EventResync, `{"reason":"ledger_unavailable"}`)
				_ = flusher.Flush() // best-effort: a dead client surfaces on the next write or ctx.Done
				return true
			}
			terminal = row.Status != runstate.StatusQueued && row.Status != runstate.StatusRunning
		}
	}
}

// ledgerEventPoll is the cross-instance tail interval.
const ledgerEventPoll = 150 * time.Millisecond
