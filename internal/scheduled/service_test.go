package scheduled

import (
	"github.com/projanvil/woca/engine/cronexpr"

	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/woca/internal/wocadb"
)

type firedRecord struct {
	taskID string
	at     time.Time
}

func openBackend(t *testing.T) Backend {
	t.Helper()
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewWocadbBackend(db)
}

// fixedClock returns a clock pinned to t0 that tests advance explicitly.
func fixedClock(t0 time.Time) (func() time.Time, func(d time.Duration)) {
	now := t0
	return func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
}

// Given a service on a fixed clock, When Add runs with a cron spec and a
// one-shot due time, Then the cron schedules the next matching minute
// after creation and the one-shot schedules exactly at its due time; given
// an empty session, an empty prompt, an invalid spec, or @once without a
// due time, Then Add rejects each.
func TestServiceAddComputesSchedule(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)
	clock, _ := fixedClock(t0)
	svc := NewService(backend, "loop", func(context.Context, Task) error { return nil }, WithClock(clock))

	// A cron spec schedules the next matching minute after creation.
	task, err := svc.Add(t.Context(), "sess-1", "standup", "run standup", "30 9 * * 1-5", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 7, 9, 30, 0, 0, time.Local) // next weekday
	if !task.NextFireAt.Equal(want) || !task.Enabled {
		t.Fatalf("Add cron = next %v enabled %v, want %v true", task.NextFireAt, task.Enabled, want)
	}

	// A one-shot schedules exactly at its due time.
	once, err := svc.Add(t.Context(), "sess-1", "reminder", "check build", cronexpr.SpecOnce, t0.Add(time.Hour))
	if err != nil || !once.NextFireAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("Add @once = %+v err=%v", once, err)
	}

	// Validation: empty session/prompt, bad spec, @once without due time.
	if _, err := svc.Add(t.Context(), "", "n", "p", "* * * * *", time.Time{}); err == nil {
		t.Error("empty session should fail")
	}
	if _, err := svc.Add(t.Context(), "s", "n", "", "* * * * *", time.Time{}); err == nil {
		t.Error("empty prompt should fail")
	}
	if _, err := svc.Add(t.Context(), "s", "n", "p", "61 * * * *", time.Time{}); err == nil {
		t.Error("invalid cron should fail")
	}
	if _, err := svc.Add(t.Context(), "s", "n", "p", cronexpr.SpecOnce, time.Time{}); err == nil {
		t.Error("@once without due time should fail")
	}
}

// Given an added cron task, When Update edits it after the clock
// advanced, Then name and prompt change and the next fire recomputes from
// the advanced now (the missed occurrence is skipped, not replayed);
// disabling keeps the row, enabling reschedules from now; Delete removes
// it and Get then yields ErrNotFound.
func TestServiceUpdateAndToggle(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)
	clock, advance := fixedClock(t0)
	svc := NewService(backend, "loop", func(context.Context, Task) error { return nil }, WithClock(clock))

	task, err := svc.Add(t.Context(), "sess-1", "", "first", "0 10 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}

	// Editing the spec recomputes the next fire from the (advanced) now;
	// the missed occurrence is skipped, not replayed.
	advance(2 * time.Hour)
	task, err = svc.Update(t.Context(), task.ID, "renamed", "second", "0 18 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if task.Prompt != "second" || task.Name != "renamed" {
		t.Fatalf("update = %+v", task)
	}
	want := time.Date(2026, 12, 6, 18, 0, 0, 0, time.Local)
	if !task.NextFireAt.Equal(want) {
		t.Fatalf("next = %v, want %v", task.NextFireAt, want)
	}

	// Disabling keeps the row; enabling reschedules from now.
	task, err = svc.SetEnabled(t.Context(), task.ID, false)
	if err != nil || task.Enabled {
		t.Fatalf("disable = %+v err=%v", task, err)
	}
	advance(12 * time.Hour)
	task, err = svc.SetEnabled(t.Context(), task.ID, true)
	if err != nil || !task.Enabled {
		t.Fatalf("enable = %+v err=%v", task, err)
	}
	want = time.Date(2026, 12, 7, 18, 0, 0, 0, time.Local)
	if !task.NextFireAt.Equal(want) {
		t.Fatalf("re-enabled next = %v, want %v", task.NextFireAt, want)
	}

	if err := svc.Delete(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(t.Context(), task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete = %v, want ErrNotFound", err)
	}
}

// Given a cron task and a one-shot added at t0, When FireDue runs before
// and after they become due, Then nothing fires at creation time, each
// fires exactly once when due, the cron re-arms at its next slot and stays
// enabled, the one-shot is disabled with its fire recorded, and a second
// pass delivers nothing newly due.
func TestFireDueLifecycle(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 30, 0, time.Local)
	clock, advance := fixedClock(t0)
	var fired []firedRecord
	svc := NewService(backend, "loop", func(_ context.Context, task Task) error {
		fired = append(fired, firedRecord{task.ID, clock()})
		return nil
	}, WithClock(clock))

	cronTask, err := svc.Add(t.Context(), "sess-1", "cron", "tick", "*/5 * * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	onceTask, err := svc.Add(t.Context(), "sess-1", "once", "once prompt", cronexpr.SpecOnce, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	// Nothing is due at creation time.
	if n, err := svc.FireDue(t.Context()); err != nil || n != 0 || len(fired) != 0 {
		t.Fatalf("FireDue at t0 = %d err=%v fired=%v, want none", n, err, fired)
	}

	// Both become due; each fires exactly once.
	advance(6 * time.Minute)
	if n, err := svc.FireDue(t.Context()); err != nil || n != 2 {
		t.Fatalf("FireDue = %d err=%v, want 2", n, err)
	}

	// The cron task re-armed at its next slot and stayed enabled; the
	// one-shot is disabled with its fire recorded.
	got, err := svc.Get(t.Context(), cronTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantNext := time.Date(2026, 12, 6, 9, 10, 0, 0, time.Local) // cron is minute-granular
	if !got.Enabled || !got.NextFireAt.Equal(wantNext) || got.LastFiredAt.IsZero() {
		t.Fatalf("cron after fire = %+v, want enabled next=%v", got, wantNext)
	}
	gotOnce, err := svc.Get(t.Context(), onceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOnce.Enabled || gotOnce.LastFiredAt.IsZero() {
		t.Fatalf("@once after fire = %+v, want disabled with fire recorded", gotOnce)
	}
	if n, err := svc.FireDue(t.Context()); err != nil || n != 0 {
		t.Fatalf("second pass = %d err=%v, want 0 (nothing newly due)", n, err)
	}
}

// Given a fire function that fails with ErrSessionGone for the cron task
// and transiently for the one-shot, When FireDue runs, Then zero
// deliveries are reported, ErrSessionGone disables the cron task without
// recording a fire, and the transient error leaves the one-shot armed
// across retry passes.
func TestFireDueFailureSemantics(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 30, 0, time.Local)
	clock, advance := fixedClock(t0)
	boom := errors.New("session busy")
	svc := NewService(backend, "loop", func(_ context.Context, task Task) error {
		if task.Spec == cronexpr.SpecOnce {
			return boom
		}
		return ErrSessionGone
	}, WithClock(clock))

	cronTask, err := svc.Add(t.Context(), "sess-gone", "cron", "tick", "*/5 * * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	onceTask, err := svc.Add(t.Context(), "sess-busy", "once", "once prompt", cronexpr.SpecOnce, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	advance(6 * time.Minute)
	if n, err := svc.FireDue(t.Context()); err != nil || n != 0 {
		t.Fatalf("FireDue = %d err=%v, want 0 deliveries", n, err)
	}

	// ErrSessionGone disables the cron task without recording a fire.
	got, err := svc.Get(t.Context(), cronTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || !got.LastFiredAt.IsZero() {
		t.Fatalf("session-gone cron = %+v, want disabled with no fire recorded", got)
	}

	// A transient error leaves the one-shot armed for the next pass.
	gotOnce, err := svc.Get(t.Context(), onceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotOnce.Enabled {
		t.Fatalf("transient-failed @once = %+v, want still enabled", gotOnce)
	}
	advance(time.Minute)
	if n, err := svc.FireDue(t.Context()); err != nil || n != 0 {
		t.Fatalf("retry pass = %d err=%v, want 0 (still failing)", n, err)
	}
	gotOnce, err = svc.Get(t.Context(), onceTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotOnce.Enabled {
		t.Fatalf("@once after retried failure = %+v, want still enabled", gotOnce)
	}
}

// Given two service loops sharing one database and ten due tasks, When
// both loops race FireDue at the same fixed claim time, Then each task is
// delivered exactly once (ten distinct deliveries).
func TestFireDueConcurrentLoops(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 30, 0, time.Local)
	clock, _ := fixedClock(t0)
	var mu sync.Mutex
	delivered := map[string]int{}
	fire := func(_ context.Context, task Task) error {
		mu.Lock()
		defer mu.Unlock()
		delivered[task.ID]++
		return nil
	}
	a := NewService(backend, "loop-a", fire, WithClock(clock))
	b := NewService(backend, "loop-b", fire, WithClock(clock))

	for i := range 10 {
		if _, err := a.Add(t.Context(), "sess", "t", "prompt", "*/1 * * * *", time.Time{}); i >= 0 && err != nil {
			t.Fatal(err)
		}
	}
	advance := t0.Add(2 * time.Minute)
	var wg sync.WaitGroup
	for _, svc := range []*Service{a, b} {
		wg.Add(1)
		go func(svc *Service) {
			defer wg.Done()
			// Fixed claim time: both loops race for the same due set.
			svc.clock = func() time.Time { return advance }
			if _, err := svc.FireDue(t.Context()); err != nil {
				t.Error(err)
			}
		}(svc)
	}
	wg.Wait()
	if len(delivered) != 10 {
		t.Fatalf("distinct delivered = %d, want 10", len(delivered))
	}
	for id, n := range delivered {
		if n != 1 {
			t.Fatalf("task %v delivered %d times, want exactly 1", id, n)
		}
	}
}

// Given a service whose id minter is a counter, When two tasks are added,
// Then ids are distinct and List returns both; Update/SetEnabled on a
// missing id yield ErrNotFound, empty-prompt and bad-spec updates fail,
// and enabling a corrupted zero-due @once row surfaces the validation
// error instead of arming the epoch.
func TestServiceListAndErrorPaths(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)
	clock, _ := fixedClock(t0)
	counter := 0
	svc := NewService(backend, "loop", func(context.Context, Task) error { return nil },
		WithClock(clock), WithIDMinter(func() string { counter++; return fmt.Sprintf("scht-%02d", counter) }))

	if list, err := svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v err=%v", list, err)
	}
	first, err := svc.Add(t.Context(), "s1", "", "p1", "0 10 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Add(t.Context(), "s2", "", "p2", "0 11 * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "scht-01" && second.ID == "scht-01" {
		t.Fatal("id minter must mint distinct ids")
	}
	list, err := svc.List(t.Context())
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %d err=%v, want 2", len(list), err)
	}

	// Update validation and not-found paths.
	if _, err := svc.Update(t.Context(), "nope", "n", "p", "* * * * *", time.Time{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}
	if _, err := svc.Update(t.Context(), first.ID, "n", "", "* * * * *", time.Time{}); err == nil {
		t.Fatal("update with empty prompt should fail")
	}
	if _, err := svc.Update(t.Context(), first.ID, "n", "p", "99 * * * *", time.Time{}); err == nil {
		t.Fatal("update with bad spec should fail")
	}
	if _, err := svc.SetEnabled(t.Context(), "nope", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("toggle missing = %v, want ErrNotFound", err)
	}
	// Enabling a corrupted row (spec "@once" with zero due) surfaces the
	// validation error instead of arming the epoch.
	if _, err := svc.SetEnabled(t.Context(), first.ID, false); err != nil {
		t.Fatal(err)
	}
	row, err := backend.Get(t.Context(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Spec, row.DueAt = cronexpr.SpecOnce, time.Time{}
	if err := backend.Update(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetEnabled(t.Context(), first.ID, true); err == nil {
		t.Fatal("enabling a zero-due @once row should fail")
	}
}

// Given a cron task whose stored spec no longer parses, When FireDue runs
// past its due time, Then the fire still delivers once and the corrupted
// row is disabled instead of looping forever.
func TestFireDueCorruptedSpecDisables(t *testing.T) {
	backend := openBackend(t)
	t0 := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)
	clock, advance := fixedClock(t0)
	svc := NewService(backend, "loop", func(context.Context, Task) error { return nil }, WithClock(clock))

	task, err := svc.Add(t.Context(), "s1", "", "p", "*/5 * * * *", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	row, err := backend.Get(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Spec = "not a cron"
	if err := backend.Update(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	advance(10 * time.Minute)
	if n, err := svc.FireDue(t.Context()); err != nil || n != 1 {
		t.Fatalf("FireDue = %d err=%v, want the fire to still deliver", n, err)
	}
	got, err := svc.Get(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled {
		t.Fatalf("corrupted cron after fire = %+v, want disabled", got)
	}
}
