// agent/todostate.go re-injects the run's todo list into the conversation:
// TodoWrite state lives in the tool registry, outside the model's context,
// so during long multi-round runs the plan drifts out of view. After each
// tool round the tools node appends the session's current list as one
// <todo-state> Human message next to the relevant-memory attachments — but
// only when the rendered list changed since the last injection. Unchanged
// snapshots and empty lists stay silent; the first message follows the
// first TodoWrite call of the run.

package agent

import (
	"context"
	"strings"
	"sync"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/machinetag"
	"github.com/projanvil/woca/engine/tools"
)

// todoSnapshotState is the re-injection's dedup table: the last snapshot
// body injected per run-scope session (the model already holds an unchanged
// list, so repeating it only spends tokens). The zero value is ready to
// use; guarded by mu because serve-mode agents run sessions concurrently.
type todoSnapshotState struct {
	mu   sync.Mutex
	last map[string]string // session -> last injected snapshot body
}

// changed records body as the session's latest snapshot and reports whether
// it differs from the previous one (true = this round should inject it).
func (t *todoSnapshotState) changed(session, body string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]string{}
	}
	if t.last[session] == body {
		return false
	}
	t.last[session] = body
	return true
}

// forget drops the session's dedup entry when its list is empty or absent,
// so a list later re-created with identical content injects again instead
// of being eaten by a stale entry. Delete on a nil map is a no-op.
func (t *todoSnapshotState) forget(session string) {
	t.mu.Lock()
	delete(t.last, session)
	t.mu.Unlock()
}

// takeTodoSnapshot returns the round's <todo-state> re-injection for the
// ctx's session: one Human message when the todo list is non-empty and its
// rendering changed since the last injection, nil otherwise. The store is
// the registry's own (subagents hold a separate registry, so their lists
// never cross sessions); an agent without a registry reads as always-empty.
func (a *Agent) takeTodoSnapshot(ctx context.Context) []messages.Message {
	if a.registry == nil {
		return nil
	}
	session := sessionFromCtx(ctx)
	todos, _, ok := a.registry.TodoStore().Get(session)
	if !ok || len(todos) == 0 {
		a.todoState.forget(session)
		return nil
	}
	body := renderTodos(todos)
	if !a.todoState.changed(session, body) {
		return nil
	}
	return []messages.Message{messages.Human(
		machinetag.TodoState + "\n" + body + "\n</todo-state>")}
}

// renderTodos formats the list the way the TodoWrite tool echoes it back:
// one "[mark] text" line per entry with the active form preferred over the
// content, and marks ">" in progress, "x" completed, "-" cancelled, " "
// pending. Kept in lockstep with tools.formatTodos; the store's
// last-update time is deliberately not rendered — a same-content rewrite
// must not look like a change.
func renderTodos(todos []tools.Todo) string {
	lines := make([]string, 0, len(todos))
	for _, td := range todos {
		mark := " "
		switch td.Status {
		case "in_progress":
			mark = ">"
		case "completed":
			mark = "x"
		case "cancelled":
			mark = "-"
		}
		text := td.Content
		if td.ActiveForm != "" {
			text = td.ActiveForm
		}
		lines = append(lines, "["+mark+"] "+text)
	}
	return strings.Join(lines, "\n")
}
