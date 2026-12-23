package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/tools"
)

// Concurrency tests for the paths shared across HTTP handlers and runs.
// These reproduce the interleavings the plain unit tests miss: restore-time
// goal notification, concurrent runs consuming memory prefetch, team status
// reads while teammates run, concurrent task claiming, and mid-run settings
// mutations (mode, tool refresh).

// TestRestoreGoalNotifiesWithoutDeadlock guards the restore path used after
// a server restart: given a goal subscriber that takes the goal mutex,
// When RestoreGoal runs on another goroutine,
// Then it notifies subscribers after releasing the mutex — completing
// without self-deadlocking and delivering the restored goal.
func TestRestoreGoalNotifiesWithoutDeadlock(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	notified := make(chan *Goal, 1)
	lead.SubscribeGoal(func(g *Goal) { notified <- g })

	done := make(chan error, 1)
	go func() { done <- lead.RestoreGoal(&Goal{Objective: "ship it"}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RestoreGoal: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RestoreGoal deadlocked while notifying subscribers")
	}
	select {
	case g := <-notified:
		if g.Objective != "ship it" {
			t.Fatalf("notified objective = %q", g.Objective)
		}
	default:
		t.Fatal("RestoreGoal did not notify subscribers")
	}
}

// TestTakeMemoryAttachmentsConcurrentRuns mimics two concurrent runs on the
// same agent, each consuming memory through its own run scope: given two
// goroutines seeding their own scope hits and taking attachments for 100
// rounds,
// When each run's take executes,
// Then it returns only its own prefetch hits (never the other run's), and
// the shared agent-level injected-key map stays mutex-guarded (Go fatals on
// concurrent map writes; -race flags the mutation).
func TestTakeMemoryAttachmentsConcurrentRuns(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	lead.mem.mu.Lock()
	lead.mem.prefetch.injected = map[string]bool{"seed": true}
	lead.mem.mu.Unlock()
	const rounds = 100
	for i := range rounds {
		var wg sync.WaitGroup
		for g := range 2 {
			wg.Go(func() {
				ctx := WithMemoryScope(t.Context())
				scope := memoryScopeFrom(ctx)
				scope.mu.Lock()
				scope.engineHits = []memory.Hit{{
					ID:      fmt.Sprintf("round-%d-run-%d", i, g),
					Summary: fmt.Sprintf("own-hit-run-%d", g),
					Content: "c",
				}}
				scope.mu.Unlock()
				got := lead.takeMemoryAttachments(ctx)
				if len(got) != 1 || !strings.Contains(got[0].Content, fmt.Sprintf("own-hit-run-%d", g)) {
					t.Errorf("round %d run %d got %+v, want its own hit only", i, g, got)
				}
			})
		}
		wg.Wait()
	}
}

// TestSetModeConcurrentReaders: given the HTTP SetMode call and Mode readers
// as checkPermission sees them running concurrently,
// When 500 writes pair with 500 reads,
// Then both sides synchronize on a.mu without a data race.
func TestSetModeConcurrentReaders(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 500 {
			lead.SetMode(config.ModeAcceptEdits)
			lead.SetMode(config.ModeBypass)
		}
	}()
	go func() {
		defer wg.Done()
		for range 500 {
			_ = lead.Mode()
		}
	}()
	wg.Wait()
}

// extraTool toggles between two tool sets so RefreshToolsNow rebuilds.
func extraTools(gen int) []coretools.Tool {
	name := fmt.Sprintf("extra-%d", gen%2)
	tool, err := coretools.FromFunc(name, "test extra tool", func(ctx context.Context, _ struct{}) (coretools.Result, error) {
		return coretools.Result{Content: "ok"}, nil
	})
	if err != nil {
		panic(err)
	}
	return []coretools.Tool{tool}
}

// TestRefreshToolsConcurrentReaders exercises the plugin-toggle path: given
// HTTP RefreshToolsNow rebuilding the tool set while a run's readers
// (ToolNames, execute's by-name lookup) iterate the same fields,
// When 200 rebuilds pair with 200 reads,
// Then the shared fields stay race-free.
func TestRefreshToolsConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(dir),
		SystemPrompt:   "test",
		WorkDir:        dir,
		PermissionMode: config.ModeBypass,
		RefreshTools: func(ctx context.Context) []coretools.Tool {
			return extraTools(time.Now().Nanosecond())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 200 {
			a.RefreshToolsNow(t.Context())
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			_ = a.ToolNames()
		}
	}()
	wg.Wait()
}

// TestClaimNextConcurrentAllClaimed: given as many concurrent claimers as
// there are tasks,
// When every claimer races the atomic Claim,
// Then a claimer that loses the race on its first candidate keeps scanning
// instead of reporting "nothing to do" — all 8 tasks end up claimed.
func TestClaimNextConcurrentAllClaimed(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	team := lead.ensureTeam()
	const n = 8
	for i := range n {
		team.list.Create(fmt.Sprintf("task %d", i), "", "")
	}
	var mu sync.Mutex
	claimed := map[string]string{} // task ID -> owner
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			owner := fmt.Sprintf("mate-%d", i)
			rec, ok := team.claimNext(owner)
			if ok {
				mu.Lock()
				claimed[rec.ID] = owner
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(claimed) != n {
		t.Fatalf("claimed %d of %d tasks concurrently; a losing claimer bailed instead of scanning on", len(claimed), n)
	}
}

// TestReleaseOwnedKeepsCompletedTask pins the release semantics: given a
// claimed task the lead marked completed after the teammate's snapshot,
// When the teammate's releaseOwned runs,
// Then it must not revert the task to pending — Release re-checks owner and
// status in the TaskList lock.
func TestReleaseOwnedKeepsCompletedTask(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	team := lead.ensureTeam()
	rec := team.list.Create("doomed", "", "")
	if _, ok := team.list.Claim(rec.ID, "alice"); !ok {
		t.Fatal("claim failed")
	}
	// The lead completes the task after alice's snapshot, then alice errors.
	if _, ok := team.list.Update(rec.ID, TaskRecordCompleted, "", ""); !ok {
		t.Fatal("update failed")
	}
	team.releaseOwned("alice")
	got, _ := team.list.Get(rec.ID)
	if got.Status != TaskRecordCompleted {
		t.Fatalf("releaseOwned reverted a completed task: status=%s owner=%s", got.Status, got.Owner)
	}
}

// TestTeamStatusConcurrentUpdates: given Status() paired with the locked
// field writes run() performs,
// When 500 updates race 500 status formats,
// Then the formatter snapshots member fields under the team mutex instead of
// reading them unlocked.
func TestTeamStatusConcurrentUpdates(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	team := lead.ensureTeam()
	m := &teammate{name: "alice", agent: lead, status: teammateIdle}
	team.mu.Lock()
	team.members["alice"] = m
	team.order = append(team.order, "alice")
	team.mu.Unlock()

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 500 {
			team.mu.Lock()
			m.status = teammateWorking
			m.note = fmt.Sprintf("note %d", i)
			m.turns = i
			team.mu.Unlock()
		}
	})
	for range 500 {
		_ = team.Status()
	}
	wg.Wait()
}

// TestTeamSpawnStopConcurrent stresses the Spawn/Stop pair: given one
// goroutine spawning teammates while another Stops and reads Status,
// When the two race,
// Then cancel is published under the team mutex — Stop may read it while the
// member is already visible — without a data race (later Spawn iterations
// may hit a duplicate and bail; fine).
func TestTeamSpawnStopConcurrent(t *testing.T) {
	lead, _ := newTeamLead(t, teammateModelScript())
	team := lead.ensureTeam()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 10 {
			name := fmt.Sprintf("mate-%d", i)
			if err := team.Spawn(ctx, name, "You do things.", nil); err != nil {
				return // later iterations may race a duplicate; fine
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 10 {
			_ = team.Stop(fmt.Sprintf("mate-%d", i), "")
			_ = team.Status()
		}
	}()
	wg.Wait()
	team.Close()
}

// TestBackgroundTaskStopBeatsLateCompletion pins the TaskStop semantics:
// given a task stopped via TaskStop,
// When the background goroutine reports its late completion through
// setFinalIfRunning,
// Then the report is dropped — the status stays stopped and the final report
// empty.
func TestBackgroundTaskStopBeatsLateCompletion(t *testing.T) {
	tm := newTaskManager()
	task, err := tm.start(t.Context(), "subject", "description", "general")
	if err != nil {
		t.Fatal(err)
	}
	task.stop(tools.StopByModel)
	// The background goroutine reports completion through setFinalIfRunning;
	// after TaskStop that report must be dropped.
	task.setFinalIfRunning(TaskCompleted, "late report")
	status, _, final := task.snapshot()
	if status != TaskStopped {
		t.Fatalf("late completion overrode stopped status: %s", status)
	}
	if final != "" {
		t.Fatalf("late completion overrode stopped report: %q", final)
	}
}

// TestAbandonGoalRunReleasesStuckRun pins the runner-exit contract: given a
// goal run abandoned mid-stream (error, cancellation, an interrupt nobody
// answers) and a newer run started afterward,
// When AbandonGoalRun is called for the stuck run and then with the stale
// id,
// Then the abandon releases the "running" bookkeeping so a later GoalStream
// is not refused with "already running", while a stale abandon has no effect
// on the newer run.
func TestAbandonGoalRunReleasesStuckRun(t *testing.T) {
	lead, _ := newTeamLead(t, language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))))
	if _, err := lead.SetGoal("stuck goal", "", 0, 0); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	s1, err := lead.GoalStream(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	run1 := lead.GoalRunID()
	if run1 == 0 {
		t.Fatal("expected a run id in flight")
	}
	// Simulate the runner exiting without draining to a terminal state
	// (breaking out of the chunk iterator abandons the run).
	for c := range s1 {
		_ = c
		break
	}
	lead.AbandonGoalRun(run1)
	if lead.GoalRunning() {
		t.Fatal("abandoned run still marked running")
	}

	// A newer run must ignore the stale abandon.
	s2, err := lead.GoalStream(ctx, nil)
	_ = s2
	if err != nil {
		t.Fatalf("re-stream after abandon: %v", err)
	}
	run2 := lead.GoalRunID()
	lead.AbandonGoalRun(run1) // stale id: no effect on run2
	if !lead.GoalRunning() {
		t.Fatal("stale abandon killed the newer run")
	}
	lead.AbandonGoalRun(run2)
}
