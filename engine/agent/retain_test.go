package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/obslog"
	"github.com/projanvil/woca/engine/settings"
)

// Given a successful run retained with auto-retain on,
// When RetainRun records the episode,
// Then auto-retain never Remember facts directly (the L2 fact layer has a
// single reviewed door, System 2 consolidation) — it records one success
// event whose observation carries the Q/A material.
func TestRetainRunStoresEpisodeMaterial(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{
		mem:     memoryRuntime{engine: f},
		workdir: "/ws",
		loadSettings: func() settings.Settings {
			s := settings.Default()
			s.LadyMAutoRetain = true
			s.LadyMSystem2 = false
			return s
		},
	}
	a.SetMemoryWorkspace("/ws/run")
	history := []messages.Message{messages.Human("fix the login bug")}
	final := []messages.Message{messages.System("sys"), messages.AI("fixed by rotating the JWT secret")}
	a.RetainRun(t.Context(), history, final, nil, nil)

	// The L2 fact layer has a single reviewed door (System 2 consolidation);
	// auto-retain writes the episode with the Q/A material only.
	if calls := f.recordedRememberCalls(); len(calls) != 0 {
		t.Fatalf("auto-retain must not Remember: %v", calls)
	}
	if len(f.events) != 1 || !strings.Contains(f.events[0], "woca/run/success") {
		t.Fatalf("events = %v", f.events)
	}
	obs := f.recordedEventObs()
	if len(obs) != 1 || !strings.Contains(obs[0], "Q: fix the login bug") ||
		!strings.Contains(obs[0], "A: fixed by rotating") {
		t.Fatalf("observation = %q", obs)
	}
}

// Given auto-retain off,
// When RetainRun runs,
// Then nothing is written.
func TestRetainRunDisabled(t *testing.T) {
	f := &fakeEngine{}
	off := settings.Default()
	off.LadyMAutoRetain = false
	a := &Agent{
		mem:     memoryRuntime{engine: f, loadSettings: func() settings.Settings { return off }},
		workdir: "/ws",
	}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil)
	if len(f.remembered) != 0 || len(f.events) != 0 {
		t.Fatal("autoretain off should write nothing")
	}
}

// Given a run with no answer messages,
// When RetainRun records the episode,
// Then the observation keeps the bare question only.
func TestRetainRunEmptyAnswerKeepsQuestionOnly(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"} // loadSettings nil -> defaults (autoretain on)
	a.RetainRun(t.Context(), []messages.Message{messages.Human("q")}, nil, nil, nil)
	if obs := f.recordedEventObs(); len(obs) != 1 || obs[0] != "q" {
		t.Fatalf("observation = %v, want the bare question", obs)
	}
}

// Given a run that errored,
// When RetainRun records,
// Then the episode outcome is error.
func TestRetainRunErrorOutcome(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, nil, errors.New("boom"), nil)
	if len(f.events) != 1 || !strings.Contains(f.events[0], "error") {
		t.Fatalf("events = %v", f.events)
	}
}

// TestRetainRunErrorWithAnswerKeepsQuestionOnly: given a failed run that
// still produced a final text,
// When RetainRun records,
// Then the answer stays out of the episode (failed answers are history, not
// fact material) — observation keeps the bare question and no facts are
// written.
func TestRetainRunErrorWithAnswerKeepsQuestionOnly(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")},
		[]messages.Message{messages.AI("half-baked answer")}, errors.New("boom"), nil)
	if obs := f.recordedEventObs(); len(obs) != 1 || obs[0] != "q" {
		t.Fatalf("observation = %v, want the bare question", obs)
	}
	if calls := f.recordedRememberCalls(); len(calls) != 0 {
		t.Fatalf("failed run must not write facts: %v", calls)
	}
}

// Given a cancelled run,
// When RetainRun records,
// Then the outcome maps to cancelled — cancel must not map to error.
func TestRetainRunCancelledOutcome(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, nil, context.Canceled, nil)
	if len(f.events) != 1 || !strings.Contains(f.events[0], "cancelled") {
		t.Fatalf("events = %v", f.events)
	}
	if strings.Contains(f.events[0], "/error") {
		t.Fatalf("cancel must not map to error: %v", f.events)
	}
}

// Given a multi-turn history whose tail includes a synthetic wrapper,
// When RetainRun records,
// Then the episode question is the LAST real human message — earlier turns
// and synthetic wrappers are skipped.
func TestRetainRunUsesLastQuestion(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	history := []messages.Message{
		messages.Human("first question"),
		messages.AI("first answer"),
		messages.Human("second question"),
		// Synthetic wrappers from earlier turns must be skipped.
		messages.Human("<relevant-memory>\nnoise\n</relevant-memory>"),
	}
	a.RetainRun(t.Context(), history, []messages.Message{messages.AI("second answer")}, nil, nil)
	obs := f.recordedEventObs()
	if len(obs) != 1 {
		t.Fatalf("observations = %v", obs)
	}
	if !strings.Contains(obs[0], "Q: second question") || strings.Contains(obs[0], "Q: first question") {
		t.Fatalf("observation = %q", obs[0])
	}
	if len(f.events) != 1 || !strings.Contains(f.events[0], "success") {
		t.Fatalf("events = %v", f.events)
	}
}

// Given an engine whose RecordEvent fails ("disk full") and the runtime's
// obs sink wired as New() does,
// When RetainRun runs,
// Then the failure is logged as retain_write_error in woca.log.
func TestRetainRunLogsWriteErrors(t *testing.T) {
	f := &fakeEngine{eventErr: errors.New("disk full")}
	root := t.TempDir()
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws", obs: obslog.New(root, true)}
	// Wire the runtime's obs sink the way New() does for real agents.
	a.mem.log = a.obsLogSink()
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil)
	data, err := os.ReadFile(filepath.Join(root, "woca.log"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if !strings.Contains(log, "retain_write_error") || !strings.Contains(log, "disk full") {
		t.Fatalf("obs log = %q", log)
	}
}

// Given a subagent,
// When RetainRun runs,
// Then it is a no-op — the write choke point is the runner path.
func TestRetainRunSubagentNoop(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws", subagent: true}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil)
	if len(f.remembered) != 0 || len(f.events) != 0 {
		t.Fatal("subagent must not retain (write choke point is the runner path)")
	}
}

// Given an agent with no memory engine,
// When RetainRun runs,
// Then it must not panic.
func TestRetainRunNilEngineNoop(t *testing.T) {
	a := &Agent{workdir: "/ws"}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil) // must not panic
}

// Given a completed goal retained in a scoped workspace,
// When RetainGoal records,
// Then it never Remember facts directly, records one goal:complete/success
// event whose observation carries GOAL/RESULT material, in the scoped
// workspace.
func TestRetainGoalStoresEpisodeMaterial(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"} // loadSettings nil -> defaults (autoretain on)
	a.SetMemoryWorkspace("/ws/goal")
	a.RetainGoal(t.Context(), "ship the auth refactor", "complete", "tests pass: 3/3", nil, nil)

	if calls := f.recordedRememberCalls(); len(calls) != 0 {
		t.Fatalf("auto-retain must not Remember: %v", calls)
	}
	if len(f.events) != 1 || f.events[0] != "woca/goal:complete/success" {
		t.Fatalf("events = %v", f.events)
	}
	obs := f.recordedEventObs()
	if len(obs) != 1 || !strings.Contains(obs[0], "GOAL: ship the auth refactor") ||
		!strings.Contains(obs[0], "RESULT(complete): tests pass: 3/3") {
		t.Fatalf("observation = %q", obs)
	}
	if wss := f.recordedEventWSs(); len(wss) != 1 || wss[0] != "/ws/goal" {
		t.Fatalf("event workspaces = %v", wss)
	}
}

// TestRetainGoalBlockedOutcome: given a blocked goal with its reason,
// When RetainGoal records,
// Then the outcome maps goal:blocked/blocked, the observation keeps the
// bare objective (the narrative is episode history, not fact material), and
// no facts are written.
func TestRetainGoalBlockedOutcome(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainGoal(t.Context(), "migrate the db", "blocked", "needs credentials", nil, nil)
	if len(f.events) != 1 || f.events[0] != "woca/goal:blocked/blocked" {
		t.Fatalf("events = %v", f.events)
	}
	if obs := f.recordedEventObs(); len(obs) != 1 || obs[0] != "migrate the db" {
		t.Fatalf("observation = %v, want the bare objective", obs)
	}
	if calls := f.recordedRememberCalls(); len(calls) != 0 {
		t.Fatalf("blocked goal must not write facts: %v", calls)
	}
}

// Given auto-retain off,
// When RetainGoal runs,
// Then nothing is written.
func TestRetainGoalDisabled(t *testing.T) {
	f := &fakeEngine{}
	off := settings.Default()
	off.LadyMAutoRetain = false
	a := &Agent{
		mem:     memoryRuntime{engine: f, loadSettings: func() settings.Settings { return off }},
		workdir: "/ws",
	}
	a.RetainGoal(t.Context(), "objective", "complete", "summary", nil, nil)
	if len(f.remembered) != 0 || len(f.events) != 0 {
		t.Fatal("autoretain off should write nothing")
	}
}

// Given an agent with no memory engine,
// When RetainGoal runs,
// Then it must not panic.
func TestRetainGoalNilEngineNoop(t *testing.T) {
	a := &Agent{workdir: "/ws"}
	a.RetainGoal(t.Context(), "objective", "complete", "summary", nil, nil) // must not panic
}

// Given a goal retained with an error,
// When RetainGoal records,
// Then the outcome maps goal:complete/error.
func TestRetainGoalErrorOutcome(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainGoal(t.Context(), "objective", "complete", "summary", errors.New("boom"), nil)
	if len(f.events) != 1 || f.events[0] != "woca/goal:complete/error" {
		t.Fatalf("events = %v", f.events)
	}
}

// Given a budget-limited goal with an empty summary,
// When RetainGoal records,
// Then the observation keeps the bare objective and the outcome maps
// goal:budget_limited/budget_limited.
func TestRetainGoalEmptySummaryKeepsObjectiveOnly(t *testing.T) {
	f := &fakeEngine{}
	a := &Agent{mem: memoryRuntime{engine: f}, workdir: "/ws"}
	a.RetainGoal(t.Context(), "objective", "budget_limited", "", nil, nil)
	if obs := f.recordedEventObs(); len(obs) != 1 || obs[0] != "objective" {
		t.Fatalf("observation = %v, want the bare objective", obs)
	}
	if len(f.events) != 1 || f.events[0] != "woca/goal:budget_limited/budget_limited" {
		t.Fatalf("events = %v", f.events)
	}
}

// Given System 2 enabled and two runs in one workspace followed by one in
// another,
// When RetainRun fires the fire-and-forget consolidation goroutines,
// Then the first run consolidates exactly once in mark mode (since=0 — the
// engine's consolidated_at stamp decides what is pending), the second is
// throttled within the interval, and the different workspace is not
// throttled by the first.
func TestSystem2ThrottledPerWorkspace(t *testing.T) {
	f := &fakeEngine{}
	on := settings.Default()
	on.LadyMSystem2 = true
	a := &Agent{
		mem:     memoryRuntime{engine: f, loadSettings: func() settings.Settings { return on }},
		workdir: "/ws",
	}
	hist := []messages.Message{messages.Human("q")}
	fin := []messages.Message{messages.AI("a")}
	a.RetainRun(t.Context(), hist, fin, nil, nil)
	// fire-and-forget goroutine: poll for it to land
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && f.recordedConsolidates() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.recordedConsolidates(); got != 1 {
		t.Fatalf("consolidates = %d, want 1", got)
	}
	// Every cycle runs in mark mode (since = 0): the engine's
	// consolidated_at stamp decides what is pending.
	if since := f.recordedConsolidateSinces(); len(since) != 1 || since[0] != 0 {
		t.Fatalf("consolidate since args = %v, want [0]", since)
	}
	// second run within the interval: throttled
	a.RetainRun(t.Context(), hist, fin, nil, nil)
	time.Sleep(250 * time.Millisecond)
	if got := f.recordedConsolidates(); got != 1 {
		t.Fatalf("throttle failed: %d", got)
	}
	// different workspace: not throttled by the first
	a.SetMemoryWorkspace("/ws2")
	a.RetainRun(t.Context(), hist, fin, nil, nil)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && f.recordedConsolidates() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.recordedConsolidates(); got != 2 {
		t.Fatalf("per-workspace throttle wrong: %d", got)
	}
}

// Given System 2 disabled,
// When RetainRun runs,
// Then no consolidation fires.
func TestSystem2DisabledNoConsolidate(t *testing.T) {
	f := &fakeEngine{}
	off := settings.Default()
	off.LadyMSystem2 = false
	a := &Agent{
		mem:     memoryRuntime{engine: f, loadSettings: func() settings.Settings { return off }},
		workdir: "/ws",
	}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil)
	time.Sleep(250 * time.Millisecond)
	if got := f.recordedConsolidates(); got != 0 {
		t.Fatalf("consolidates = %d, want 0", got)
	}
}

// Given System 2 on with the 60s minimum interval,
// When the first RetainRun fires,
// Then exactly one consolidation runs.
func TestSystem2RespectsIntervalSetting(t *testing.T) {
	f := &fakeEngine{}
	on := settings.Default()
	on.LadyMSystem2 = true
	on.LadyMSystem2Interval = 60 // minimum allowed
	a := &Agent{mem: memoryRuntime{engine: f, loadSettings: func() settings.Settings { return on }}, workdir: "/ws"}
	a.RetainRun(t.Context(),
		[]messages.Message{messages.Human("q")}, []messages.Message{messages.AI("a")}, nil, nil)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && f.recordedConsolidates() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := f.recordedConsolidates(); got != 1 {
		t.Fatalf("consolidates = %d, want 1", got)
	}
}

// TestRunQuestionSkipsStopNoticeTag: given histories whose tail is a
// persisted stop notice (`<run-stopped .../>`, appended by the server on
// cancellation; system2Due throttles per workspace, the pending set is the
// engine's consolidated_at mark, so only the interval is tested here),
// When runQuestion extracts,
// Then the machine tag is not the round's question — it falls back to the
// previous real human message, a lone notice (any cause: user_stop,
// parked_ttl, server_stop, lease_lost) yields no question at all.
func TestRunQuestionSkipsStopNoticeTag(t *testing.T) {
	msgs := []messages.Message{
		messages.Human("summarize the migration"),
		messages.AI("partial work"),
		messages.Human(`<run-stopped run="run-9" reason="user_stop"/>`),
	}
	if q := runQuestion(msgs); q != "summarize the migration" {
		t.Fatalf("runQuestion = %q, want the human before the stop notice", q)
	}
	// A stop notice with no earlier human yields no question at all.
	if q := runQuestion([]messages.Message{messages.Human(`<run-stopped run="run-9" reason="parked_ttl"/>`)}); q != "" {
		t.Fatalf("runQuestion over a lone stop notice = %q, want empty", q)
	}
	// Every stop cause produces the same tag prefix, so the skip is
	// cause-agnostic: server_stop (shutdown-aborted) and lease_lost must be
	// skipped exactly like user_stop and parked_ttl.
	for _, cause := range []string{"user_stop", "parked_ttl", "server_stop", "lease_lost"} {
		lone := messages.Human(`<run-stopped run="run-9" reason="` + cause + `"/>`)
		if q := runQuestion([]messages.Message{lone}); q != "" {
			t.Fatalf("runQuestion over a lone %s stop notice = %q, want empty", cause, q)
		}
	}
}

// Given the system2Due throttle per workspace,
// When the first check, a second within the interval, and a different
// workspace run,
// Then the first is due, the second is throttled, and the other workspace
// is not throttled by the first.
func TestSystem2DueThrottle(t *testing.T) {
	m := memoryRuntime{}
	if !m.system2Due("w", 60) {
		t.Fatal("first check must be due")
	}
	if m.system2Due("w", 60) {
		t.Fatal("second check within the interval must be throttled")
	}
	if !m.system2Due("other", 60) {
		t.Fatal("different workspace must not be throttled by the first")
	}
}
