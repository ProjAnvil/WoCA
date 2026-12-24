// executor.go is A2A's in-process executor (Inproc): it maps task requests
// onto the host's sessions, queue and wake driver — side-session creation,
// a tagged notification, and an event-streamed run outcome.

package a2a

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"iter"
	"strings"
	"time"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/projanvil/woca/engine/logging"
	"github.com/rs/zerolog"
)

// pollInterval is the target-session status poll cadence while a delegation
// runs. The wake run is asynchronous by nature (it goes through the queued
// notification the wake driver drains); polling the durable session state is
// the observer — the same state the drawer badge and the global SSE stream
// read.
const pollInterval = 500 * time.Millisecond

// Inproc is the in-process executor: A2A task semantics over the host's
// sessions, queue and wake driver — no sockets, no serialization. It
// implements the engine's Executor, so the delegate tool and the loopback
// wire face share one implementation.
type Inproc struct {
	Host Host
	Log  zerolog.Logger
}

// NewInproc builds the executor over a host.
func NewInproc(host Host, log zerolog.Logger) *Inproc {
	return &Inproc{Host: host, Log: logging.Component(log, "a2a")}
}

// Handle runs one delegation: ensure the side session (creating it — the
// drawer badge surface), queue the tagged notification, then follow the
// session's run state to its outcome.
//
// Task.ID is the target session's workspace|context: one delegation context
// maps to one session, and a second delegation arriving mid-run is
// coalesced by the session's input queue (the queue merges it into the
// active run) — the wake chain's semantics, not a refusal.
//
// req.Metadata["workspace"] carries the target as the caller spelled it —
// a workspace path, display name, or path suffix; resolution goes through
// the host's workspace list.
func (in *Inproc) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		ws := in.resolveTarget(req.Metadata["workspace"])
		if ws == "" {
			yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: unknown workspace %q", req.Metadata["workspace"]))
			return
		}
		contextID := req.ContextID
		if contextID == "" {
			contextID = mintContextID()
		}
		taskID := ws + "|" + contextID
		caller := in.enrichCaller(req.Caller)

		title := delegationTitle(caller, req.Message)
		sessionID, created, err := in.Host.EnsureSideSession(ctx, ws, contextID, caller, title)
		if err != nil {
			yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: side session: %w", err))
			return
		}
		if created {
			in.Log.Info().Str("workspace", ws).Str("session", sessionID).Str("context", contextID).Msg("a2a side session created")
		}
		task := enginea2a.Task{
			ID:            taskID,
			ContextID:     contextID,
			State:         enginea2a.TaskSubmitted,
			StatusMessage: "delegation accepted",
			Caller:        caller,
		}
		if !yield(enginea2a.TaskEvent{Task: task}, nil) {
			return
		}

		in.Host.QueueDelegation(sessionID, caller, req.Message)
		task.State = enginea2a.TaskWorking
		task.StatusMessage = ""
		if !yield(enginea2a.TaskEvent{Task: task}, nil) {
			return
		}

		// Follow the durable run state to the outcome. ctx bounds the wait;
		// the caller (tool ctx or wire request) decides how long to listen.
		for {
			if ctx.Err() != nil {
				return
			}
			status := in.Host.SessionStatus(ctx, sessionID)
			switch status {
			case "running":
				// still working
			case "awaiting":
				task.State = enginea2a.TaskInputRequired
				task.StatusMessage = "The target session is waiting for input — answer it in its chat view."
				yield(enginea2a.TaskEvent{Task: task}, nil)
				return
			default:
				task.State = enginea2a.TaskCompleted
				task.StatusMessage = in.Host.LastReply(ctx, sessionID)
				yield(enginea2a.TaskEvent{Task: task}, nil)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pollInterval):
			}
		}
	}
}

// Cancel stops the target session's active run. The task id encodes
// workspace|context; the session lookup goes through the host.
func (in *Inproc) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		i := strings.LastIndex(taskID, "|")
		if i <= 0 || i == len(taskID)-1 {
			yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: unknown task %q", taskID))
			return
		}
		ws, contextID := taskID[:i], taskID[i+1:]
		sessionID, _, err := in.Host.EnsureSideSession(ctx, ws, contextID, "", "")
		if err != nil {
			yield(enginea2a.TaskEvent{}, err)
			return
		}
		in.Host.CancelSessionRun(sessionID)
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID:        taskID,
			ContextID: contextID,
			State:     enginea2a.TaskCanceled,
		}}, nil)
	}
}

// resolveTarget maps a workspace spelling (path, display name, or path
// suffix) onto a known workspace path; "" when nothing matches.
func (in *Inproc) resolveTarget(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	for _, ws := range in.Host.Workspaces() {
		if ws == name || strings.EqualFold(in.Host.WorkspaceName(ws), name) {
			return ws
		}
	}
	lower := strings.ToLower(strings.TrimPrefix(name, "/"))
	for _, ws := range in.Host.Workspaces() {
		if strings.HasSuffix(strings.ToLower(ws), lower) {
			return ws
		}
	}
	return ""
}

// enrichCaller upgrades the tool's session-scoped caller identity
// ("session:<id>") to a workspace identity when the host can resolve it.
func (in *Inproc) enrichCaller(caller string) string {
	const pfx = "session:"
	if sid, ok := strings.CutPrefix(caller, pfx); ok {
		if ws := in.Host.WorkspaceOfSession(sid); ws != "" {
			return "workspace:" + in.Host.WorkspaceName(ws)
		}
	}
	return caller
}

// mintContextID generates a random delegation context id.
func mintContextID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ctx-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// delegationTitle presets the side session's drawer title: caller plus the
// delegation's first line, truncated like sessionTitle would.
func delegationTitle(caller, message string) string {
	if caller == "" {
		caller = "A2A"
	}
	first := strings.TrimSpace(message)
	if i := strings.IndexAny(first, "\r\n"); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	if len([]rune(first)) > 40 {
		first = string([]rune(first)[:39]) + "…"
	}
	return caller + ": " + first
}
