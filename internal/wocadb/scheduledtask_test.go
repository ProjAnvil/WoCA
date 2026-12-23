package wocadb

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func mkTask(id string, nextInMS int64, enabled bool) ScheduledTask {
	return ScheduledTask{
		ID: id, SessionID: "sess-1", Name: "task " + id, Prompt: "do " + id,
		Spec: "*/5 * * * *", NextFireAt: Now() + nextInMS, Enabled: enabled,
		CreatedAt: Now(),
	}
}

// Given a created scheduled task, When CRUD operations run, Then the row
// round-trips by ID, a full-field update replaces name/prompt/spec/
// enabled/next-fire, listing sees it, the first delete reports true and a
// second false, and get/update after delete fail with
// ErrScheduledTaskNotFound.
func TestScheduledTaskLifecycle(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()

	st := mkTask("st-1", 0, true)
	if err := db.CreateScheduledTask(ctx, st); err != nil {
		t.Fatal(err)
	}
	got, err := db.ScheduledTaskByID(ctx, "st-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != st.Name || got.Spec != st.Spec || !got.Enabled || got.NextFireAt != st.NextFireAt {
		t.Fatalf("roundtrip = %+v, want %+v", got, st)
	}

	// Full-field update replaces name, prompt, spec, schedule, and enabled.
	got.Name = "renamed"
	got.Prompt = "new prompt"
	got.Spec = "@once"
	got.Enabled = false
	got.NextFireAt = Now() + 5000
	if err := db.UpdateScheduledTask(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, err := db.ScheduledTaskByID(ctx, "st-1")
	if err != nil {
		t.Fatal(err)
	}
	if again.Name != "renamed" || again.Prompt != "new prompt" || again.Spec != "@once" || again.Enabled {
		t.Fatalf("update = %+v", again)
	}

	// Listing sees the row; deletion removes it and reports existence.
	list, err := db.ScheduledTasks(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v err=%v, want 1 row", list, err)
	}
	if ok, err := db.DeleteScheduledTask(ctx, "st-1"); err != nil || !ok {
		t.Fatalf("delete = %v err=%v, want true", ok, err)
	}
	if ok, err := db.DeleteScheduledTask(ctx, "st-1"); err != nil || ok {
		t.Fatalf("second delete = %v err=%v, want false", ok, err)
	}
	if _, err := db.ScheduledTaskByID(ctx, "st-1"); !errors.Is(err, ErrScheduledTaskNotFound) {
		t.Fatalf("get after delete = %v, want ErrScheduledTaskNotFound", err)
	}
	if err := db.UpdateScheduledTask(ctx, got); !errors.Is(err, ErrScheduledTaskNotFound) {
		t.Fatalf("update after delete = %v, want ErrScheduledTaskNotFound", err)
	}
}

// Given overdue, future, and disabled tasks, When ClaimDueScheduledTasks
// runs, Then only the overdue enabled row is claimed and a second claim
// under the held lease sees nothing; Complete stamps the fire time,
// re-arms the next fire, and rejects a stale owner (fence token); a
// released/expired lease lets a replacement loop claim again.
func TestClaimDueScheduledTasks(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	now := time.Now()

	overdue := mkTask("overdue", -60000, true)    // due a minute ago
	future := mkTask("future", 600000, true)      // due in ten minutes
	disabled := mkTask("disabled", -60000, false) // due but disabled
	for _, st := range []ScheduledTask{overdue, future, disabled} {
		if err := db.CreateScheduledTask(ctx, st); err != nil {
			t.Fatal(err)
		}
	}

	claimed, err := db.ClaimDueScheduledTasks(ctx, now, 10, "loop-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].ID != "overdue" {
		t.Fatalf("claimed = %+v, want only the overdue row", claimed)
	}

	// A second claim while the lease holds sees nothing.
	if again, err := db.ClaimDueScheduledTasks(ctx, now.Add(time.Second), 10, "loop-2", time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("second claim = %v err=%v, want none while leased", again, err)
	}

	// Complete stamps the fire, clears the lease, and re-arms.
	next := now.Add(5 * time.Minute).UnixMilli()
	if err := db.CompleteScheduledTask(ctx, "overdue", "loop-1", next, now.UnixMilli(), true); err != nil {
		t.Fatal(err)
	}
	got, err := db.ScheduledTaskByID(ctx, "overdue")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastFiredAt != now.UnixMilli() || got.NextFireAt != next {
		t.Fatalf("after complete = %+v", got)
	}

	// Complete from a stale owner is rejected (fence token).
	if err := db.CompleteScheduledTask(ctx, "overdue", "loop-1", next, now.UnixMilli(), true); !errors.Is(err, ErrScheduledTaskNotFound) {
		t.Fatalf("stale complete = %v, want ErrScheduledTaskNotFound", err)
	}

	// An expired lease becomes claimable again by a replacement loop.
	if err := db.ReleaseScheduledTaskClaim(ctx, "overdue", "loop-1"); err != nil {
		t.Fatal(err)
	}
	if re, err := db.ClaimDueScheduledTasks(ctx, now.Add(2*time.Hour), 10, "loop-2", time.Minute); err != nil || len(re) != 2 {
		t.Fatalf("late claim = %v err=%v, want overdue+future", re, err)
	}
}

// Given 20 due tasks and two loops claiming concurrently, When both
// claims run, Then the rows partition with no overlap and every task is
// claimed exactly once.
func TestClaimDueScheduledTasksNoOverlap(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	for i := range 20 {
		if err := db.CreateScheduledTask(ctx, mkTask(taskID(i), -1000, true)); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for _, loop := range []string{"a", "b"} {
		wg.Add(1)
		go func(loop string) {
			defer wg.Done()
			got, err := db.ClaimDueScheduledTasks(ctx, time.Now(), 20, loop, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, st := range got {
				if seen[st.ID] {
					t.Errorf("task %s claimed twice", st.ID)
				}
				seen[st.ID] = true
			}
		}(loop)
	}
	wg.Wait()
	if len(seen) != 20 {
		t.Fatalf("distinct claimed = %d, want 20", len(seen))
	}
}

func taskID(i int) string {
	return fmt.Sprintf("st-%02d", i)
}
