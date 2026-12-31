// runs.go is the run-creation core: admission gating, prompt/attachment
// assembly, run registration and the in-process start path. The HTTP
// face lives in runapi.go; queue dispatch in dispatch.go.

package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/platform/tenancy"
	"github.com/projanvil/woca/engine/tracing"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/wocadb"
)

var attachmentMIMEs = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true,
	"image/webp": true,
}

func (s *Server) lookupRun(id string) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[id]
}

func shortHost() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "unknown"
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	return host
}

// RunStateCounts reports the role's run-state for the service gauges:
// active = registered runs not yet terminal, queued = runs waiting on
// their session admission gate.
func (s *Server) RunStateCounts() (active, queued int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, run := range s.runs {
		if !run.isDone() {
			active++
		}
	}
	q, _ := s.admission.stats()
	return active, q
}

// runComment is one parked inline review comment (the Changes/preview
// surfaces collect them; they ride the next run's prompt as file:line
// context for the model).
type runComment struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// buildPrompt appends the parked review comments to the prompt as a
// structured block the model can anchor to files and lines.
func buildPrompt(prompt string, comments []runComment) string {
	if len(comments) == 0 {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\n<inline-review-comments>\n")
	for _, c := range comments {
		fmt.Fprintf(&b, "- %s:%d: %s\n", c.File, c.Line, strings.TrimSpace(c.Text))
	}
	b.WriteString("</inline-review-comments>")
	return b.String()
}

// runAttachment is one image attached to a prompt (base64-encoded).
type runAttachment struct {
	Name     string `json:"name"`
	MimeType string `json:"mime_type"`
	Data     string `json:"data"`
}

// humanMessage builds the prompt message, upgrading it to multimodal content
// blocks when image attachments are present.
func humanMessage(prompt string, atts []runAttachment) (messages.Message, error) {
	if len(atts) == 0 {
		return messages.Human(prompt), nil
	}
	if len(atts) > maxAttachments {
		return messages.Message{}, fmt.Errorf("too many attachments (max %d)", maxAttachments)
	}
	blocks := []messages.ContentBlock{messages.TextBlock{Text: prompt}}
	total := 0
	for _, a := range atts {
		if !attachmentMIMEs[a.MimeType] {
			return messages.Message{}, fmt.Errorf("unsupported attachment type %q", a.MimeType)
		}
		decoded, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil {
			return messages.Message{}, fmt.Errorf("attachment %q is not valid base64", a.Name)
		}
		total += len(decoded)
		if total > maxAttachmentBytes {
			return messages.Message{}, fmt.Errorf("attachments exceed the %d MB limit", maxAttachmentBytes>>20)
		}
		blocks = append(blocks, messages.ImageBlock{MimeType: a.MimeType, Base64: a.Data})
	}
	return messages.Message{Role: messages.RoleHuman, Content: prompt, ContentBlocks: blocks}, nil
}

// refreshDebugLog re-reads the persisted debug-log setting before each run so
// a toggle made from ANOTHER process (another serve instance, a TUI session)
// applies here dynamically; the store itself stays cheap while off. A store
// locked open by --debug-log ignores disables.
func (s *Server) refreshDebugLog() {
	if s.agent == nil || s.agent.Obs() == nil || s.settings == nil {
		return
	}
	s.agent.Obs().SetEnabled(s.settings.Load().DebugLog)
}

// startRun creates a run that continues the given session (or a new one when
// sessionID is empty) and persists the resulting transcript back to the
// session on completion. workspace records which project the session belongs
// to (empty falls back to the server's workdir) so the UI can group sessions.
// human is the fully-built prompt message (possibly with image content
// blocks).
// maxRetainedRuns caps how many finished runs stay in the registry: each Run
// keeps its full event history, so long-lived serve processes would otherwise
// grow without bound. Live subscribers hold the *Run directly, so pruning
// never cuts an active SSE stream.
const maxRetainedRuns = 64

// registerRun records a run for event subscription and prunes finished old
// runs beyond the retention cap. Runs that have not reached a terminal event
// are never dropped.
func (s *Server) registerRun(id string, run *Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[id] = run
	s.runOrder = append(s.runOrder, id)
	for len(s.runOrder) > maxRetainedRuns {
		oldest := s.runs[s.runOrder[0]]
		if oldest == nil || !oldest.isDone() {
			break
		}
		delete(s.runs, s.runOrder[0])
		s.runOrder = s.runOrder[1:]
	}
}

// newRunContext assembles the context every server-started run executes
// under (plain, goal, wake and command runs): cancelable, scoped to the run
// workspace (a values-only ctx decoration, so the system prompt environment,
// the file/shell tools, memory prefetch/tools and auto-retain all resolve
// the session workspace while concurrent runs share the agent safely; see
// agent.WithRunWorkspace and internal/runws), carrying the run's session
// policy (permission mode/plan resolved per session — see
// agent.WithSessionPolicy), tagged with the final run/session identity
// so every span, tool call and background notification inside the run
// correlates to the session that owns it (N2 invariant), and — when the
// local-sandbox setting enables it — scoped to a per-run local VM
// sandbox executor (decorateRunSandbox; the returned teardown destroys
// the container and must ride the Run's finish, never this context).
// sid must be the FINAL session id — generate it first (see
// newRegisteredRun), never pass an unresolved input id.
//
// origin is the context the run was triggered from (usually the HTTP
// request). The run's LIVENESS deliberately derives from Background — a
// local run must outlive its request — but the origin's tenant identity is
// plain context data and crosses that seam values-only (the same
// attach-only pattern enqueueRun uses for dispatched runs): with it present,
// the run's ledger writes (Start, the event mirror, session-state marks)
// run under the tenant-transaction prologue and tag their rows with the
// originating tenant instead of the 'local' default. A tenantless origin
// (personal edition, unauthenticated forms) injects nothing — unchanged
// behavior.
func (s *Server) newRunContext(origin context.Context, id, sid, workspace string) (context.Context, context.CancelFunc, func(), error) {
	ctx, cancel := context.WithCancel(agent.WithRunWorkspace(context.Background(), workspace))
	if tc, ok := tenancy.FromContext(origin); ok && !tc.IsZero() {
		ctx = tenancy.NewContext(ctx, tc)
	}
	if s.agent != nil {
		ctx = agent.WithSessionPolicy(ctx, sid, s.agent.PolicySource())
	}
	// Telemetry correlation: every span inside this run (tools, LLM calls,
	// skill loads) carries the run/session identity.
	ctx = tracing.WithRun(ctx, id, sid)
	ctx, sandboxClose, err := s.decorateRunSandbox(ctx, workspace)
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return ctx, cancel, sandboxClose, nil
}

// newRegisteredRun creates a Run, registers it on the server, and resolves
// the session id, workspace default and loaded history shared by the normal
// and command-run paths. The session id is resolved BEFORE the run context
// is built so even a session-less run executes scoped to its generated
// session id (N2: the ctx must carry the final identity, not the input).
// origin supplies the run's tenant identity (see newRunContext). An error
// means the run could not be scoped (local sandbox provisioning refuses
// to fall back silently): no Run was created.
func (s *Server) newRegisteredRun(origin context.Context, sessionID, workspace string) (*Run, string, string, []messages.Message, error) {
	id := newRunID()
	sid := sessionID
	if sid == "" {
		sid = newSessionID()
	}
	if workspace == "" {
		workspace = s.workdir
	}
	ctx, cancel, sandboxClose, err := s.newRunContext(origin, id, sid, workspace)
	if err != nil {
		return nil, sid, workspace, nil, err
	}
	run := newRun(id, s.agent, ctx, cancel)
	if s.parkedTTL != 0 {
		run.parkedTTL = s.parkedTTL
	}
	run.sandboxClose = sandboxClose
	s.registerRun(id, run)
	history := s.sessions.load(run.ctx, sid)
	return run, sid, workspace, history, nil
}

// errQueueFull is returned by startRun (and surfaced as HTTP 409) when a
// session already has maxQueuedPerSession runs waiting on its gate.
var errQueueFull = errors.New("session run queue is full")

// runOptions annotates how a run was initiated: auto marks a wake-driver
// run (its run_started event gains auto/trigger), and trigger names the
// queued notification tag that started it.
type runOptions struct {
	auto    bool
	trigger string
}

// startRun creates, registers and launches a run behind the session
// admission gate. It returns the run, the session id and the queue
// position (0 = running immediately). errQueueFull is returned when the
// session already has maxQueuedPerSession runs waiting.
// In dispatch mode (DispatchToQueue) the run goes to the shared queue
// instead — see enqueueRun.
func (s *Server) startRun(ctx context.Context, sessionID string, human messages.Message, workspace string, atts []runAttachment) (*Run, string, int, error) {
	return s.startRunWith(ctx, sessionID, human, workspace, atts, runOptions{})
}

// startRunWith is startRun with the wake driver's run annotations (opts).
// Wake runs are ordinary runs — same admission gate, ledger, persistence and
// permission posture; opts only decorates the run_started event (and the
// dispatch-mode log line, since a queued run carries no local events).
func (s *Server) startRunWith(ctx context.Context, sessionID string, human messages.Message, workspace string, atts []runAttachment, opts runOptions) (*Run, string, int, error) {
	if s.dispatch {
		if opts.auto {
			// No auto marker exists on the ledger row (the executor's run
			// events live on another instance); the log line is the local
			// trace that this queued run is a wake.
			s.log.Info().Str("session", sessionID).Str("trigger", opts.trigger).Msg("auto-wake run dispatched to queue")
		}
		return s.enqueueRun(ctx, sessionID, human, workspace, atts)
	}
	run, sid, workspace, _, err := s.newRegisteredRun(ctx, sessionID, workspace) // preloaded history discarded: reloaded after acquiring the gate so the previous run's persisted reply is visible
	if err != nil {
		return nil, sid, -1, err
	}
	s.log.Info().Str("run", run.id).Str("session", sid).Msg("run queued")
	s.refreshDebugLog()
	if obs := s.agent.Obs(); obs != nil {
		s.agent.SetObsRun(workspace, sid, run.id)
		obsFields := map[string]any{"session": sid, "run": run.id}
		if opts.auto {
			obsFields["auto"] = true
			obsFields["trigger"] = opts.trigger
		}
		obs.Log("info", "run_start", obsFields)
	}
	w, pos, ok := s.admission.enter(sid, func(p int) {
		run.emit(Event{Type: EventQueuePosition, Data: map[string]any{"position": p}})
	})
	if !ok {
		run.finish(EventError, map[string]any{"message": "session run queue is full"})
		return nil, sid, -1, errQueueFull
	}
	if pos > 0 {
		run.emit(Event{Type: EventRunQueued, Data: map[string]any{"position": pos}})
	}
	// Session run-state tracking: mark on start, flip on interrupt parking,
	// clear on the terminal event. clearSessionState is compare-and-clear, so
	// a queued run promoted behind this one never loses its row.
	run.onFinish = func() {
		// WithoutCancel keeps the run's tenant value while shedding its
		// cancellation: the terminal hook can fire after the run context
		// ended, and the durable clear must still go through.
		s.clearSessionState(context.WithoutCancel(run.ctx), sid, run.id)
		// Loop closure: a clean finish hands the session back to the wake
		// driver — a notification that landed after the final tool-round
		// drain queued with the session busy, so the finish is its last
		// chance to wake. Cancelled or errored runs skip it: their turn
		// never completed, and restarting a session the user just stopped
		// would fight the user.
		if run.ranClean() {
			s.wakeAfterRun(sid)
		}
	}
	run.onPark = func() { s.markSessionState(context.WithoutCancel(run.ctx), sid, wocadb.SessionAwaiting, run.id) }
	run.onResume = func() { s.markSessionState(context.WithoutCancel(run.ctx), sid, wocadb.SessionRunning, run.id) }
	go func() {
		if w != nil {
			if promoted, abortCause := s.admission.wait(run.ctx, sid, w); !promoted {
				// Cancelled while queued (cancelRun cancelled run.ctx — a
				// user stop) or aborted by server shutdown (admission stop).
				// cancelRun is the single write point for the cause; the
				// done payload carries the stamped cause.
				run.cancelRun(abortCause)
				run.finish(EventDone, map[string]any{"cancelled": true, "reason": run.stopCause()})
				// The queued cancel never reaches the onDone below (the run
				// never started). Its derived history (prompt + stop
				// notice) is DEFERRED, not saved here: writing now would
				// land outside the admission window — the in-flight
				// holder's completion save is a full overwrite built from
				// the history it loaded at start, so this write would be
				// clobbered. The finalizer persists it from inside the
				// holder's save→release window instead (completeRun's
				// drain), or immediately when the session is idle / the
				// server is shutting down (see finalizer.go). The run never
				// held the gate, so completeRun must not release it.
				s.enqueueCancelFinalizer(sid, func() {
					s.completeRun(runCompletion{
						run: run, sid: sid, workspace: workspace,
						human: &human, heldGate: false,
					})
				})
				return
			}
		}
		// Externalized run state (Phase 2): the database row is created when
		// the run actually starts executing — the one_active_run_per_session
		// constraint then holds across instances. A uniqueness failure means
		// another instance is running this session (crash-leftover rows are
		// reaped by their lease expiring), so this run errors out instead of
		// double-executing.
		if s.ledger != nil {
			thread := agent.NewThreadID()
			run.mu.Lock()
			run.thread = thread
			run.mu.Unlock()
			if err := s.ledger.Start(run.ctx, runstate.Run{
				RunID: run.id, SessionID: sid, ThreadID: thread,
			}, s.workerID, runLeaseDuration); err != nil {
				s.log.Warn().Str("run", run.id).Str("session", sid).Err(err).Msg("run rejected by the run ledger")
				run.finish(EventError, map[string]any{"message": "session is running on another instance"})
				// This path releases the gate WITHOUT a completeRun save of
				// its own; any queued-cancel finalizers waiting on this
				// "holder" must still join the release window here, or they
				// would sit in the FIFO until the session's next run (or
				// shutdown flush).
				s.drainCancelFinalizers(sid)
				s.admission.release(sid)
				return
			}
			s.trackRunLease(run, sid)
		}
		started := map[string]any{}
		if opts.auto {
			// Wake provenance for the UI: only wake runs carry the marker.
			started["auto"] = true
			started["trigger"] = opts.trigger
		}
		run.emit(Event{Type: EventRunStarted, Data: started})
		s.markSessionState(run.ctx, sid, wocadb.SessionRunning, run.id)
		history := s.sessions.load(run.ctx, sid)
		// Todo sidecar restore (B9, PM §4.5): a process with no live list
		// for the session (first run after a restart) seeds it from the
		// sidecar BEFORE the run starts, so TodoWrite's merge baseline
		// includes the pre-restart items.
		s.restoreTodos(sid)
		run.start(append(history, human), func(final []messages.Message) {
			// Single completion point: persist (clean transcript or derived
			// cancelled history), then release the gate and re-check wake —
			// see completeRun for the ordering invariants. The derivation
			// bases on the history this run started from (base). A cancelled
			// round also hands its partial transcript (what already streamed,
			// spec D1) to the derivation.
			var partial []messages.Message
			if final == nil {
				partial = run.partialTranscript()
			}
			s.completeRun(runCompletion{
				run: run, sid: sid, workspace: workspace,
				human: &human, base: history, final: final, partial: partial, heldGate: true,
			})
		})
	}()
	return run, sid, pos, nil
}

// startCommandRun creates a run that executes a harness-side command
// (file-level /undo and /redo, no model turn) behind the session admission
// gate: the run executes the command, streams its fixed output as a normal
// delta, and persists the command turn to the session transcript like any
// turn. It returns the run, the session id and the queue position (0 =
// executing immediately); errQueueFull mirrors startRunWith.
//
// T7 admission ordering: a command run is a session TURN (it appends the
// command and its output to the transcript), so it takes the same per-session
// gate as model runs. The former ungated path snapshotted the history and
// full-overwrite saved at once: a concurrently finishing holder — whose
// completion save is a full overwrite built from ITS start-time history —
// silently dropped either the command turn or the holder's reply,
// last-writer-wins. Gating also orders the command's file mutation itself:
// undoing a file change while the run that recorded it is still executing
// would race that run's later edits, so the revert must wait for the holder
// too.
//
// UX: an idle session grants the gate on the spot, so /undo stays as instant
// as before; a busy session queues the command FIFO like any prompt (the
// web's file-level undo bypasses this path entirely — POST /api/workspace/undo).
//
// Run ledger parity with model runs: the command run executes locally (it
// never dispatches — the undo log it replays is this process's in-memory
// FileHistory), but it is a registered, streaming run all the same, so when
// the ledger is configured it takes a row, mirrors its events and holds the
// lease exactly like a locally executed model run. That keeps the multi-
// instance serving contract symmetric: a client following the run from
// another instance (or after a reconnect) replays the command turn's events
// from run_events instead of a 404, and the one_active_run_per_session
// constraint orders this local writer against runs executing elsewhere —
// closing the cross-instance gap the local admission gate cannot cover. The
// undo STACK itself stays process-local (a /undo landing on an instance that
// never executed the session's model runs finds nothing to revert); that
// locality is inherent to the in-memory FileHistory design and unchanged
// here — the row makes the turn visible and ordered, not the undo portable.
func (s *Server) startCommandRun(origin context.Context, sessionID string, human messages.Message, workspace string, command func(context.Context, []messages.Message) ([]messages.Message, string)) (*Run, string, int, error) {
	run, sid, workspace, _, err := s.newRegisteredRun(origin, sessionID, workspace) // preloaded history discarded: reloaded after acquiring the gate so the holder's persisted reply is visible
	if err != nil {
		return nil, sid, -1, err
	}
	s.log.Info().Str("run", run.id).Str("session", sid).Str("command", human.Content).Msg("command run")
	s.refreshDebugLog()
	if obs := s.agent.Obs(); obs != nil {
		s.agent.SetObsRun(workspace, sid, run.id)
		obs.Log("info", "run_start", map[string]any{"session": sid, "run": run.id})
	}
	w, pos, ok := s.admission.enter(sid, func(p int) {
		run.emit(Event{Type: EventQueuePosition, Data: map[string]any{"position": p}})
	})
	if !ok {
		run.finish(EventError, map[string]any{"message": "session run queue is full"})
		return nil, sid, -1, errQueueFull
	}
	if pos > 0 {
		run.emit(Event{Type: EventRunQueued, Data: map[string]any{"position": pos}})
	}
	go func() {
		if w != nil {
			if promoted, abortCause := s.admission.wait(run.ctx, sid, w); !promoted {
				// Cancelled while queued or aborted by server shutdown —
				// the same deferred-persistence posture as a queued model
				// run: the derived history (command + stop notice) joins the
				// holder's save→release window via the finalizer queue. The
				// run never held the gate, so completeRun must not release.
				run.cancelRun(abortCause)
				run.finish(EventDone, map[string]any{"cancelled": true, "reason": run.stopCause()})
				s.enqueueCancelFinalizer(sid, func() {
					s.completeRun(runCompletion{
						run: run, sid: sid, workspace: workspace,
						human: &human, heldGate: false,
					})
				})
				return
			}
		}
		// Ledger wiring, mirroring startRunWith's post-promotion block: the
		// command run registers in the run ledger (born running under this
		// worker's lease) and mirrors its events, so cross-instance SSE replay
		// sees command turns and the session constraint rejects the run while
		// another instance holds the session. A Start failure releases the
		// gate through the same error posture as a model run.
		if s.ledger != nil {
			thread := agent.NewThreadID()
			run.mu.Lock()
			run.thread = thread
			run.mu.Unlock()
			if err := s.ledger.Start(run.ctx, runstate.Run{
				RunID: run.id, SessionID: sid, ThreadID: thread,
			}, s.workerID, runLeaseDuration); err != nil {
				s.log.Warn().Str("run", run.id).Str("session", sid).Err(err).Msg("run rejected by the run ledger")
				run.finish(EventError, map[string]any{"message": "session is running on another instance"})
				s.drainCancelFinalizers(sid)
				s.admission.release(sid)
				return
			}
			s.trackRunLease(run, sid)
		}
		run.emit(Event{Type: EventRunStarted, Data: map[string]any{}})
		history := s.sessions.load(run.ctx, sid)
		run.startWith(func() ([]messages.Message, error) {
			// The command may rewrite the history it was handed (/compact
			// does); what it returns is what the session keeps.
			kept, output := command(run.ctx, history)
			run.emit(Event{Type: EventDelta, Data: map[string]any{"text": output + "\n"}})
			return append(append([]messages.Message(nil), kept...), human, messages.AI(output)), nil
		}, func(final []messages.Message) {
			// Single completion point (see completeRun): persist the command
			// turn, drain the session's deferred saves, then release the gate
			// so the next promoted run is guaranteed to see this turn.
			s.completeRun(runCompletion{
				run: run, sid: sid, workspace: workspace,
				human: &human, base: history, final: final, heldGate: true,
			})
		})
	}()
	return run, sid, pos, nil
}

// logObsRunEnd records the run's completion and persists the message-level
// dump (full transcript + state summary) for observability. The dump's
// workspace is the run's session workspace — not the server's startup
// directory — so debugging a multi-workspace run reads the directory the
// run actually operated in.
func (s *Server) logObsRunEnd(sid, runID, workspace string, final []messages.Message) {
	obs := s.agent.Obs()
	if obs == nil {
		return
	}
	obs.Log("info", "run_end", map[string]any{"messages": len(final)})
	obs.DumpMessages(final, map[string]any{
		"sessions_dir": s.sessions.dir,
		"workdir":      workspace,
	})
}

// finishType returns the terminal event type ("done" or "error") recorded by
// finish; "" before the terminal event.
func (r *Run) finishType() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finishKind
}
