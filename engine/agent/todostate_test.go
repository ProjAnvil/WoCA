package agent

import (
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/engine/tracing"
)

// newTodoAgent builds a bare agent around a fresh registry, the way the
// injection sees one in production (the registry owns the TodoStore).
func newTodoAgent(t *testing.T) *Agent {
	t.Helper()
	return &Agent{registry: tools.NewRegistry(t.TempDir())}
}

// Given a session with no todo list,
// When the first TodoWrite call lands and the next tool round takes a
// snapshot,
// Then the round carries one Human message rendered with the TodoWrite
// echo's own marks, wrapped in the machine tag.
func TestTodoSnapshotInjectsFirstRoundAfterWrite(t *testing.T) {
	a := newTodoAgent(t)
	ctx := t.Context()
	if got := a.takeTodoSnapshot(ctx); got != nil {
		t.Fatalf("take before any write = %v, want nil", got)
	}
	a.registry.TodoStore().Set("", []tools.Todo{
		{Content: "draft the seam", Status: "pending"},
		{Content: "wire the injector", Status: "in_progress", ActiveForm: "wiring the injector"},
		{Content: "test it", Status: "completed"},
		{Content: "ship it", Status: "cancelled"},
	})
	got := a.takeTodoSnapshot(ctx)
	if len(got) != 1 {
		t.Fatalf("take after write = %d messages, want 1", len(got))
	}
	if got[0].Role != messages.RoleHuman {
		t.Fatalf("snapshot role = %v, want human", got[0].Role)
	}
	want := "<todo-state>\n" +
		"[ ] draft the seam\n" +
		"[>] wiring the injector\n" +
		"[x] test it\n" +
		"[-] ship it\n" +
		"</todo-state>"
	if got[0].Content != want {
		t.Fatalf("snapshot = %q, want %q", got[0].Content, want)
	}
}

// Given an injected snapshot,
// When the list is re-set with unchanged content — even a same-content
// rewrite that bumps the store's update time —
// Then nothing re-injects; a content change re-injects the new rendering
// exactly once.
func TestTodoSnapshotDedupsUntilTheListChanges(t *testing.T) {
	a := newTodoAgent(t)
	ctx := t.Context()
	items := []tools.Todo{{Content: "one", Status: "pending"}}
	a.registry.TodoStore().Set("", items)
	if got := a.takeTodoSnapshot(ctx); len(got) != 1 {
		t.Fatalf("first take = %d messages, want 1", len(got))
	}
	if got := a.takeTodoSnapshot(ctx); len(got) != 0 {
		t.Fatalf("unchanged take = %v, want none", got)
	}
	// A rewrite with identical content bumps updatedAt but changes nothing
	// the model sees.
	a.registry.TodoStore().Set("", append([]tools.Todo(nil), items...))
	if got := a.takeTodoSnapshot(ctx); len(got) != 0 {
		t.Fatalf("same-content rewrite take = %v, want none", got)
	}
	a.registry.TodoStore().Set("", []tools.Todo{{Content: "one", Status: "completed"}})
	got := a.takeTodoSnapshot(ctx)
	if len(got) != 1 || !strings.Contains(got[0].Content, "[x] one") {
		t.Fatalf("changed take = %v, want refreshed [x] snapshot", got)
	}
	if got := a.takeTodoSnapshot(ctx); len(got) != 0 {
		t.Fatalf("take after change = %v, want none", got)
	}
}

// Given an injected list,
// When it is cleared,
// Then injecting stops with no cleared-state notice, and re-creating the
// same list injects again — the dedup entry dies with the list, not the
// session.
func TestTodoSnapshotSilentWhenListEmpty(t *testing.T) {
	a := newTodoAgent(t)
	ctx := t.Context()
	a.registry.TodoStore().Set("", []tools.Todo{{Content: "only", Status: "pending"}})
	if got := a.takeTodoSnapshot(ctx); len(got) != 1 {
		t.Fatalf("first take = %d messages, want 1", len(got))
	}
	a.registry.TodoStore().Set("", nil)
	if got := a.takeTodoSnapshot(ctx); got != nil {
		t.Fatalf("cleared take = %v, want nil", got)
	}
	a.registry.TodoStore().Set("", []tools.Todo{{Content: "only", Status: "pending"}})
	if got := a.takeTodoSnapshot(ctx); len(got) != 1 {
		t.Fatalf("re-created take = %d messages, want 1", len(got))
	}
}

// Given two sessions with separate todo lists,
// When one run takes its snapshot,
// Then it reads exactly its own bucket — the other session's list neither
// injects into this run nor poisons its dedup table.
func TestTodoSnapshotSessionsAreIsolated(t *testing.T) {
	a := newTodoAgent(t)
	a.registry.TodoStore().Set("s1", []tools.Todo{{Content: "theirs", Status: "pending"}})
	ctx2 := tracing.WithRun(t.Context(), "r2", "s2")
	if got := a.takeTodoSnapshot(ctx2); got != nil {
		t.Fatalf("session 2 take = %v, want nil (list belongs to session 1)", got)
	}
	a.registry.TodoStore().Set("s2", []tools.Todo{{Content: "mine", Status: "in_progress"}})
	got := a.takeTodoSnapshot(ctx2)
	if len(got) != 1 || !strings.Contains(got[0].Content, "[>] mine") {
		t.Fatalf("session 2 take = %v, want own snapshot", got)
	}
}

// Given a bare agent without a registry,
// When it takes a snapshot,
// Then it skips the injection instead of panicking.
func TestTodoSnapshotNilRegistryIsSilent(t *testing.T) {
	a := &Agent{}
	if got := a.takeTodoSnapshot(t.Context()); got != nil {
		t.Fatalf("nil-registry take = %v, want nil", got)
	}
}

// Given a persisted history holding <todo-state> and <relevant-memory>
// notices beside the user's request,
// When the retain pass extracts the run's question,
// Then both notice tags are skipped and the question stays the user's
// words.
func TestRunQuestionSkipsTodoStateLikeRelevantMemory(t *testing.T) {
	msgs := []messages.Message{
		messages.Human("refactor the engine"),
		messages.Human("<todo-state>\n[ ] step\n</todo-state>"),
		messages.Human("<relevant-memory>\nfact\n</relevant-memory>"),
	}
	if q := runQuestion(msgs); q != "refactor the engine" {
		t.Fatalf("runQuestion = %q, want the user's request", q)
	}
}
