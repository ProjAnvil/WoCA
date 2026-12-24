// tool.go is the ScheduledTask tool's agent-facing half: the lazy Service
// slot and the tool any session's agent uses to create, list, reschedule,
// toggle, and delete durable scheduled tasks.

package scheduled

import (
	"github.com/projanvil/woca/engine/cronexpr"

	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agent/queue"
	"github.com/projanvil/woca/engine/tools"
)

// Slot is the late-bound service holder the agent tool closes over. The
// embedding order needs it: the tool must join the agent's toolset at build
// time, but the Service (and its backend) only exists once the settings
// database is open — which happens during the same build. Until Store runs,
// the tool answers "unavailable" instead of silently no-op'ing.
type Slot struct {
	mu  sync.Mutex
	svc *Service
}

// Store installs the service. Called once, after the settings database is
// open and before the firing loop starts.
func (p *Slot) Store(s *Service) {
	p.mu.Lock()
	p.svc = s
	p.mu.Unlock()
}

// Get returns the installed service (nil when the feature is off).
func (p *Slot) Get() *Service {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.svc
}

const scheduledTaskDescription = `Manage durable scheduled tasks that survive restarts and are visible in the Scheduled Tasks panel. A task is bound to a session and delivers its prompt to that session as a scheduled-task notification when due — the session's agent then acts on it like new user input.

Spec is either a cron expression (5 fields: minute hour day-of-month month day-of-week, local time) or "@once" with due_at (RFC3339) for a one-shot reminder. Disabling a task pauses it; the skipped window is not replayed on re-enable.

Actions:
- create: session_id (defaults to this session), name, prompt, spec, due_at (for @once)
- list: list=true
- update: update_id plus any of name, prompt, spec, due_at
- toggle: toggle_id + enabled (true/false)
- delete: delete_id`

type scheduledTaskArgs struct {
	SessionID string `json:"session_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	Spec      string `json:"spec,omitempty"`
	DueAt     string `json:"due_at,omitempty"`
	List      bool   `json:"list,omitempty"`
	UpdateID  string `json:"update_id,omitempty"`
	ToggleID  string `json:"toggle_id,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
	DeleteID  string `json:"delete_id,omitempty"`
}

// TaskTools returns the ScheduledTask tool bound to the slot. The tool is the
// agent-facing half of the feature: any session's agent can list, create,
// reschedule, pause or delete tasks (including other sessions' — the panel
// and the API are the human-facing halves of the same surface).
func TaskTools(slot *Slot) []coretools.Tool {
	t := tools.MustTool(coretools.FromFunc("ScheduledTask", scheduledTaskDescription,
		func(ctx context.Context, args scheduledTaskArgs) (coretools.Result, error) {
			svc := slot.Get()
			if svc == nil {
				return coretools.Result{Content: "Error: scheduled tasks are unavailable in this deployment (no settings database)"}, nil
			}
			dueAt, err := parseDueAt(args.DueAt)
			if err != nil {
				return coretools.Result{Content: "Error: " + err.Error()}, nil
			}
			switch {
			case args.DeleteID != "":
				if err := svc.Delete(ctx, args.DeleteID); err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				return coretools.Result{Content: "Deleted " + args.DeleteID}, nil
			case args.ToggleID != "":
				if args.Enabled == nil {
					return coretools.Result{Content: "Error: toggle requires enabled (true/false)"}, nil
				}
				task, err := svc.SetEnabled(ctx, args.ToggleID, *args.Enabled)
				if err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				return coretools.Result{Content: fmt.Sprintf("%s enabled=%v next=%s", task.ID, task.Enabled, formatTime(task.NextFireAt))}, nil
			case args.UpdateID != "":
				task, err := svc.Get(ctx, args.UpdateID)
				if err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				name, prompt, spec := task.Name, task.Prompt, task.Spec
				if args.Name != "" {
					name = args.Name
				}
				if args.Prompt != "" {
					prompt = args.Prompt
				}
				if args.Spec != "" {
					spec = args.Spec
				}
				// An explicit empty due_at on an @once update is a prompt
				// error the model should see; leaving it unset keeps the
				// stored one.
				stored := task.DueAt
				if !dueAt.IsZero() {
					stored = dueAt
				}
				updated, err := svc.Update(ctx, args.UpdateID, name, prompt, spec, stored)
				if err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				return coretools.Result{Content: fmt.Sprintf("Updated %s (%s), next fire %s", updated.ID, updated.Spec, formatTime(updated.NextFireAt))}, nil
			case args.List:
				tasks, err := svc.List(ctx)
				if err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				if len(tasks) == 0 {
					return coretools.Result{Content: "(no scheduled tasks)"}, nil
				}
				var b strings.Builder
				for _, task := range tasks {
					fmt.Fprintf(&b, "%s  %-14s %-12s %s\n", task.ID, task.Spec, enabledMark(task.Enabled), previewText(task.Name+": "+task.Prompt, 48))
				}
				return coretools.Result{Content: b.String()}, nil
			default:
				session := args.SessionID
				if session == "" {
					session = queue.SessionFrom(ctx)
				}
				if session == "" {
					return coretools.Result{Content: "Error: creating a task requires session_id in single-session surfaces"}, nil
				}
				spec := args.Spec
				if spec == "" && !dueAt.IsZero() {
					spec = cronexpr.SpecOnce
				}
				task, err := svc.Add(ctx, session, args.Name, args.Prompt, spec, dueAt)
				if err != nil {
					return coretools.Result{Content: "Error: " + err.Error()}, nil
				}
				return coretools.Result{Content: fmt.Sprintf("Scheduled %s (%s). Next fire %s; durable across restarts; manage with update_id/toggle_id/delete_id=%s.", task.ID, task.Spec, formatTime(task.NextFireAt), task.ID)}, nil
			}
		}))
	return []coretools.Tool{t}
}

func parseDueAt(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("due_at must be RFC3339: %w", err)
	}
	return t, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "(none)"
	}
	return t.Format(time.RFC3339)
}

func enabledMark(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "paused"
}

func previewText(s string, max int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return s
}
