// skilltool.go carries the Skill tool, the durable task-list tool family
// (task_create/get/update/list) and the inter-teammate SendMessage tool.
package agent

import (
	"context"
	"fmt"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
)

// skillTool exposes loaded skills via the Skill tool. The available-skill
// list is workspace-scoped (see skillsFor), so it lives in the system prompt
// (rebuilt per run) instead of this static description.
func (a *Agent) skillTool() []coretools.Tool {
	if len(a.skills) == 0 && a.skillsForFn == nil {
		return nil
	}
	desc := "Execute a skill by name, expanding it into instructions to follow. The system prompt lists the skills available in the current workspace."
	t := tools.MustTool(coretools.FromFunc("Skill", desc,
		func(ctx context.Context, args skillArgs) (coretools.Result, error) {
			s, ok := skills.Find(a.skillsFor(ctx), args.Skill)
			if !ok {
				return coretools.Result{}, fmt.Errorf("unknown skill %q", args.Skill)
			}
			return coretools.Result{Content: skills.Expand(s, args.Args)}, nil
		}))
	return []coretools.Tool{t}
}

type skillArgs struct {
	Skill string         `json:"skill"`
	Args  map[string]any `json:"args,omitempty"`
}

func skillList(list []skills.Skill) string {
	var b strings.Builder
	for _, s := range list {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
	}
	return b.String()
}

// taskListTools exposes TaskCreate/Get/Update/List over the task list.
func (a *Agent) taskListTools() []coretools.Tool {
	create := tools.MustTool(coretools.FromFunc("TaskCreate", `Add a task to the session's task list. A task is a durable unit of work — id (task-N), subject, description, status starting at pending — that persists across turns; in a team the list is shared with teammates, and creating a task wakes idle ones. Break multi-step work into tasks up front, one per meaningful unit, instead of carrying the plan in your head. depends_on lists task ids that must be completed before this task can be claimed.`, a.taskCreate))
	get := tools.MustTool(coretools.FromFunc("TaskGet", `Fetch one task from the task list by id. Returns the task as a "[id] status (owner): subject" line — the owner shows once the task is claimed, and the description is not included. Use TaskList to find ids. Unknown ids error.`, a.taskGet))
	update := tools.MustTool(coretools.FromFunc("TaskUpdate", `Change a task's status, subject, or description by id; omitted fields keep their current value. Status values are pending, in_progress, completed, and cancelled — move a task to completed as soon as it is done, not in batches. Moving an unowned pending task to in_progress claims it: in a team this makes you the owner, and the claim fails while dependencies are incomplete or the task is already taken. In a team, a task owned by another teammate can only be changed by the lead.`, a.taskUpdate))
	list := tools.MustTool(coretools.FromFunc("TaskList", `List every task in the task list, sorted by id, one "[id] status (owner): subject" line each; "(no tasks)" when the list is empty. Check it before planning or claiming work so nothing is duplicated or missed.`, a.runTaskList))
	return []coretools.Tool{create, get, update, list}
}

type taskCreateArgs struct {
	Subject     string   `json:"subject" desc:"Short imperative summary of the work"`
	Description string   `json:"description" desc:"What the task involves, enough to do it without extra context"`
	ActiveForm  string   `json:"active_form,omitempty" desc:"Present-tense label for the task"`
	DependsOn   []string `json:"depends_on,omitempty" desc:"Ids of tasks that must be completed before this one can be claimed"`
}

func (a *Agent) taskCreate(ctx context.Context, args taskCreateArgs) (coretools.Result, error) {
	list := a.currentTaskList()
	rec := list.CreateDeps(args.Subject, args.Description, args.ActiveForm, args.DependsOn)
	// New work must wake idle teammates: the spawn prompt promises "you
	// will be woken when there is work", and without the poke an all-idle
	// team would sleep until the idle timeout while the task sits pending.
	if team := a.currentTeam(); team != nil {
		for _, name := range team.memberNames() {
			team.poke(name)
		}
	}
	return coretools.Result{Content: fmt.Sprintf("Created task %s: %s", rec.ID, rec.Subject)}, nil
}

type taskGetArgs struct {
	TaskID string `json:"task_id" desc:"Id of the task, e.g. task-3"`
}

// TaskStatus, its four constants, ErrTaskNotFound and BackgroundTaskInfo
// moved to internal/agent/activity with the seam (F1) — the activity
// package owns the snapshot vocabulary its interfaces carry — and are
// re-exported here under their historical names; see activity_delegate.go.

func (a *Agent) taskGet(ctx context.Context, args taskGetArgs) (coretools.Result, error) {
	rec, ok := a.currentTaskList().Get(args.TaskID)
	if !ok {
		return coretools.Result{}, fmt.Errorf("no task with id %q", args.TaskID)
	}
	return coretools.Result{Content: formatTaskRecord(rec)}, nil
}

type taskUpdateArgs struct {
	TaskID      string `json:"task_id" desc:"Id of the task to change"`
	Status      string `json:"status,omitempty" desc:"pending, in_progress, completed, or cancelled"`
	Subject     string `json:"subject,omitempty" desc:"New subject; omit to keep the current one"`
	Description string `json:"description,omitempty" desc:"New description; omit to keep the current one"`
}

func (a *Agent) taskUpdate(ctx context.Context, args taskUpdateArgs) (coretools.Result, error) {
	list := a.currentTaskList()
	if existing, ok := list.Get(args.TaskID); ok && a.currentTeam() != nil {
		// Team scope: ownership is enforced. Claiming happens by moving an
		// unowned pending task to in_progress; a task owned by someone else
		// is only editable by the lead.
		if existing.Owner != "" && existing.Owner != a.agentName && a.agentName != LeadName {
			return coretools.Result{}, fmt.Errorf("task %s is owned by %s", args.TaskID, existing.Owner)
		}
		if TaskRecordStatus(args.Status) == TaskRecordInProgress && existing.Owner == "" && existing.Status == TaskRecordPending {
			claimed, ok := list.Claim(args.TaskID, a.agentName)
			if !ok {
				return coretools.Result{}, fmt.Errorf("task %s cannot be claimed (dependencies incomplete or already taken)", args.TaskID)
			}
			return coretools.Result{Content: formatTaskRecord(claimed)}, nil
		}
	}
	rec, ok := list.Update(args.TaskID, TaskRecordStatus(args.Status), args.Subject, args.Description)
	if !ok {
		return coretools.Result{}, fmt.Errorf("no task with id %q", args.TaskID)
	}
	return coretools.Result{Content: formatTaskRecord(rec)}, nil
}

type taskListArgs struct{}

func (a *Agent) runTaskList(ctx context.Context, args taskListArgs) (coretools.Result, error) {
	recs := a.currentTaskList().List()
	if len(recs) == 0 {
		return coretools.Result{Content: "(no tasks)"}, nil
	}
	var b strings.Builder
	for _, rec := range recs {
		b.WriteString(formatTaskRecord(rec))
		b.WriteString("\n")
	}
	return coretools.Result{Content: b.String()}, nil
}

func formatTaskRecord(t TaskRecord) string {
	if t.Owner != "" {
		return fmt.Sprintf("[%s] %s (%s): %s", t.ID, t.Status, t.Owner, t.Subject)
	}
	return fmt.Sprintf("[%s] %s: %s", t.ID, t.Status, t.Subject)
}

// sendMessageTool exposes SendMessage over the message bus (team coordination
// plumbing). It is a no-op error when no bus is configured.
func (a *Agent) sendMessageTool() []coretools.Tool {
	if a.bus == nil {
		return nil
	}
	t := tools.MustTool(coretools.FromFunc("SendMessage", "Send a message to another agent/recipient. In a team, recipients are teammate names or \"lead\"; messages are pushed (an idle teammate wakes to process them).", a.sendMessage))
	return []coretools.Tool{t}
}

type sendMessageArgs struct {
	Recipient string `json:"recipient"`
	Content   string `json:"content"`
}

func (a *Agent) sendMessage(ctx context.Context, args sendMessageArgs) (coretools.Result, error) {
	if args.Recipient == "" {
		return coretools.Result{}, fmt.Errorf("recipient is required")
	}
	if team := a.currentTeam(); team != nil {
		team.Send(a.agentName, args.Recipient, args.Content)
		return coretools.Result{Content: fmt.Sprintf("Sent message to %s.", args.Recipient)}, nil
	}
	a.bus.Send("main", args.Recipient, args.Content)
	return coretools.Result{Content: fmt.Sprintf("Sent message to %s.", args.Recipient)}, nil
}
