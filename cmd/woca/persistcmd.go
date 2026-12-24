// persistcmd.go is the CLI's session-persistence tail: saving the last
// session sidecars (todos, tasks, goal) and the transcript strip the
// resume path re-reads.

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/session"
)

// endSession persists the last-session snapshot and runs SessionEnd hooks.
func endSession(ctx context.Context, history []messages.Message, a *agent.Agent) {
	saveLastSession(history, a)
	if a != nil {
		_ = a.RunSessionEnd(ctx, "exit")
	}
}

func saveLastSession(history []messages.Message, a *agent.Agent) {
	if len(history) == 0 && a == nil {
		return
	}
	path := filepath.Join(session.DefaultDir(), "last-session.jsonl")
	st := session.State{Messages: history}
	if a != nil {
		st.PlanMode = a.PlanMode()
		st.Todos = todosToSession(a.Todos())
		st.Tasks = tasksToSession(a.Tasks())
	}
	if err := session.SaveState(path, st); err != nil {
		fmt.Fprintf(os.Stderr, "woca: save session: %v\n", err)
	}
}

// todosToSession maps agent todos to the persisted session representation.
func todosToSession(todos []tools.Todo) []session.Todo {
	out := make([]session.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, session.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}

// todosFromSession maps persisted todos back to agent todos.
func todosFromSession(todos []session.Todo) []tools.Todo {
	out := make([]tools.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, tools.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}

// tasksToSession maps agent tasks to the persisted session representation.
func tasksToSession(tasks []agent.TaskRecord) []session.Task {
	out := make([]session.Task, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, session.Task{ID: t.ID, Subject: t.Subject, Description: t.Description, Status: string(t.Status)})
	}
	return out
}

// tasksFromSession maps persisted tasks back to agent tasks.
func tasksFromSession(tasks []session.Task) []agent.TaskRecord {
	out := make([]agent.TaskRecord, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, agent.TaskRecord{ID: t.ID, Subject: t.Subject, Description: t.Description, Status: agent.TaskRecordStatus(t.Status)})
	}
	return out
}

func stripSystem(msgs []messages.Message) []messages.Message {
	out := msgs[:0]
	for _, m := range msgs {
		if m.Role != messages.RoleSystem {
			out = append(out, m)
		}
	}
	return out
}
