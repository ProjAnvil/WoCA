package scheduled

import (
	"github.com/projanvil/woca/engine/cronexpr"

	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/internal/wocadb"
)

func newToolEnv(t *testing.T) (*Slot, *Service) {
	t.Helper()
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := NewService(NewWocadbBackend(db), "tool-loop", func(context.Context, Task) error { return nil })
	slot := &Slot{}
	slot.Store(svc)
	return slot, svc
}

func invokeTool(t *testing.T, tool coretools.Tool, args map[string]any) string {
	t.Helper()
	res, err := tool.Invoke(t.Context(), args)
	if err != nil {
		t.Fatalf("invoke %v: %v", args, err)
	}
	return res.Content
}

func findTaskTool(t *testing.T, slot *Slot) coretools.Tool {
	t.Helper()
	for _, tool := range TaskTools(slot) {
		if tool.Name() == "ScheduledTask" {
			return tool
		}
	}
	t.Fatal("ScheduledTask tool not found")
	return nil
}

// Given the ScheduledTask tool over a live service, When create, list,
// update, toggle and delete invocations run, Then each reports the
// expected output, the task persists through every step (list shows id and
// enabled mark, update reschedules, toggle pauses), and delete empties the
// store.
func TestScheduledTaskToolLifecycle(t *testing.T) {
	slot, svc := newToolEnv(t)
	tool := findTaskTool(t, slot)

	// Create with an explicit session and a cron spec.
	out := invokeTool(t, tool, map[string]any{
		"session_id": "sess-1", "name": "watch", "prompt": "check feeds", "spec": "*/10 * * * *",
	})
	if !strings.Contains(out, "Scheduled scht-") || !strings.Contains(out, "*/10 * * * *") {
		t.Fatalf("create out = %q", out)
	}
	tasks, err := svc.List(t.Context())
	if err != nil || len(tasks) != 1 {
		t.Fatalf("list = %v err=%v", tasks, err)
	}
	id := tasks[0].ID

	// List shows the task with its spec and enabled mark.
	out = invokeTool(t, tool, map[string]any{"list": true})
	if !strings.Contains(out, id) || !strings.Contains(out, "enabled") {
		t.Fatalf("list out = %q", out)
	}

	// Update reschedules; toggle pauses.
	out = invokeTool(t, tool, map[string]any{"update_id": id, "spec": "0 * * * *"})
	if !strings.Contains(out, "0 * * * *") {
		t.Fatalf("update out = %q", out)
	}
	out = invokeTool(t, tool, map[string]any{"toggle_id": id, "enabled": false})
	if !strings.Contains(out, "enabled=false") {
		t.Fatalf("toggle out = %q", out)
	}
	got, err := svc.Get(t.Context(), id)
	if err != nil || got.Enabled {
		t.Fatalf("toggle persisted = %+v err=%v, want paused", got, err)
	}

	// Delete removes it.
	out = invokeTool(t, tool, map[string]any{"delete_id": id})
	if !strings.Contains(out, "Deleted") {
		t.Fatalf("delete out = %q", out)
	}
	if list, err := svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("after delete = %v err=%v", list, err)
	}
}

// Given a ScheduledTask tool, When creating with due_at alone, a bad
// due_at, a bad spec, and no session on an unscoped context, Then due_at
// alone selects @once with RFC3339 parsing, the bad inputs surface as tool
// error text rather than panics, and the unscoped context refuses implicit
// session targeting.
func TestScheduledTaskToolCreateDefaults(t *testing.T) {
	slot, svc := newToolEnv(t)
	tool := findTaskTool(t, slot)

	// due_at alone selects @once and parses RFC3339.
	due := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	out := invokeTool(t, tool, map[string]any{"session_id": "s", "prompt": "once", "due_at": due})
	if !strings.Contains(out, "@once") {
		t.Fatalf("@once create out = %q", out)
	}
	tasks, _ := svc.List(t.Context())
	if len(tasks) != 1 || tasks[0].Spec != cronexpr.SpecOnce {
		t.Fatalf("tasks = %+v", tasks)
	}

	// Bad due_at and bad spec surface as tool errors, not panics.
	if out := invokeTool(t, tool, map[string]any{"session_id": "s", "prompt": "x", "due_at": "tomorrow"}); !strings.Contains(out, "Error") {
		t.Fatalf("bad due_at out = %q", out)
	}
	if out := invokeTool(t, tool, map[string]any{"session_id": "s", "prompt": "x", "spec": "77 * * * *"}); !strings.Contains(out, "Error") {
		t.Fatalf("bad spec out = %q", out)
	}
	// An unscoped context (TUI-style) refuses implicit session targeting.
	if out := invokeTool(t, tool, map[string]any{"prompt": "x", "spec": "* * * * *"}); !strings.Contains(out, "Error") {
		t.Fatalf("unscoped create out = %q", out)
	}
}

// Given a slot with no service stored, When the ScheduledTask tool lists,
// Then it reports itself unavailable.
func TestScheduledTaskToolWithoutService(t *testing.T) {
	tool := findTaskTool(t, &Slot{})
	out := invokeTool(t, tool, map[string]any{"list": true})
	if !strings.Contains(out, "unavailable") {
		t.Fatalf("no-service out = %q", out)
	}
}
