// taskmanager.go is the background-task runtime: the backgroundTask
// type (output capture, settle, cancellation, completion text) and the
// per-agent TaskManager registry (start, lookup, prune, tail, stop,
// notifications). The Task tool surface lives in tasktools.go.
package agent

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/engine/tracing"
)

// toolCallIDKey carries the executing tool call's identity through ctx.
// toolsNode installs it for every executed call; the subagent child node
// wrapper installs the PARENT's Task call id (design §3.2) so the child's
// per-run keys (specRunID suffix) and shell-owner attribution follow the
// spawning call.
type toolCallIDKey struct{}

type toolCallCtx struct {
	id string
}

func withToolCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallIDKey{}, toolCallCtx{id: id})
}

func toolCallIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(toolCallIDKey{}).(toolCallCtx)
	return v.id
}

// CallIDFrom returns the executing tool call's id from ctx ("" outside a
// tool call). Hosts driving derived work (the workflow plane's task
// sessions) stamp the same origin their own calls carry.
func CallIDFrom(ctx context.Context) string {
	return toolCallIDFrom(ctx)
}

// WithCallOrigin stamps ctx with the run and tool-call identity that
// spawned externally driven work — the subagent child node's carrier pair
// (design §3.2), opened to hosts: per-run keys follow the spawning call
// and shells attribute to owner. Bound sessions (engine.BindSession)
// enter through here.
func WithCallOrigin(ctx context.Context, callID, owner string) context.Context {
	ctx = withToolCallID(ctx, callID)
	return tools.WithShellOwner(ctx, owner)
}

// graphCarrierKey reports whether key is one of the named unexported
// context-carrier types in the pinned langgraph-golang fork's graph package,
// matched by type identity via reflection (the module is pinned; the tests
// fail loudly if this stops matching).
func graphCarrierKey(key any, names ...string) bool {
	t := reflect.TypeOf(key)
	if t == nil || t.PkgPath() != "github.com/projanvil/langchain-golang/langgraph/graph" {
		return false
	}
	for _, name := range names {
		if t.Name() == name {
			return true
		}
	}
	return false
}

// detachRunMetaCtx hides the fork's execution-meta carrier from a background
// subagent run. The run loop publishes its checkpoint position under
// executionMetaKey as a *checkpoint.Config it keeps mutating in place
// between supersteps (persist's `*currentCfg = cfg`), and a nested run's
// staticNext reads it through the CALLER's ctx — for a background child on
// its own goroutine that read races the parent's writes. Foreground subgraph
// children are covered by the fork's own subgraph machinery (their runs are
// driven through the parent's executor).
type detachRunMetaCtx struct{ context.Context }

func (d detachRunMetaCtx) Value(key any) any {
	if graphCarrierKey(key, "executionMetaKey") {
		return nil
	}
	return d.Context.Value(key)
}

// backgroundTask is a Task (subagent) running in the background.
type backgroundTask struct {
	ID          string
	Subject     string
	Description string
	// subagent is the display name of the subagent definition running the
	// task (subagentName).
	subagent string

	// session is the starting run's session id (sessionFromCtx); "" outside a
	// run scope. The completion notification is delivered to it.
	session string
	// startedAt / endedAt bracket the task: set at start, endedAt on the
	// terminal transition only.
	startedAt time.Time
	// done is closed exactly once, when the task first leaves the running
	// state (completion or TaskStop), releasing TaskOutput waiters. Immutable
	// after start, like the exported fields above.
	done chan struct{}
	// exited is closed by the run goroutine when it returns, so StopAll can
	// settle stopped tasks before shutdown continues. Nil on bare tasks
	// (unit tests without a goroutine).
	exited chan struct{}
	// onChange, when set at start, fires with the owner session when the
	// task leaves the running state (terminal transition). Immutable after
	// start; nil on bare tasks (unit tests), like the nil cancel in stop.
	onChange func()

	mu        sync.Mutex
	status    TaskStatus
	output    []string
	final     string
	cancel    context.CancelFunc
	endedAt   time.Time
	stoppedBy tools.StopOrigin
}

func (t *backgroundTask) appendOutput(line string) {
	if line == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for part := range strings.SplitSeq(line, "\n") {
		if part != "" {
			t.output = append(t.output, part)
		}
	}
	if len(t.output) > 200 {
		t.output = t.output[len(t.output)-200:]
	}
}

func (t *backgroundTask) snapshot() (TaskStatus, string, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status, strings.Join(t.output, "\n"), t.final
}

func (t *backgroundTask) setFinal(status TaskStatus, final string) {
	t.mu.Lock()
	wasRunning := t.status == TaskRunning
	t.status = status
	t.final = final
	if wasRunning {
		t.endedAt = time.Now()
		t.signalDone()
	}
	t.mu.Unlock()
	t.fireChange(wasRunning)
}

// setFinalIfRunning records a terminal state only while the task is still
// running: a completion arriving after TaskStop must not flip the stopped
// status back to completed. It reports whether this call performed the
// terminal transition.
func (t *backgroundTask) setFinalIfRunning(status TaskStatus, final string) bool {
	t.mu.Lock()
	moved := t.finishIfRunningLocked(status, final)
	t.mu.Unlock()
	t.fireChange(moved)
	return moved
}

// finishIfRunningLocked moves a running task to its terminal state; the
// caller holds mu.
func (t *backgroundTask) finishIfRunningLocked(status TaskStatus, final string) bool {
	if t.status != TaskRunning {
		return false
	}
	t.status = status
	t.final = final
	t.endedAt = time.Now()
	t.signalDone()
	return true
}

// signalDone closes the done channel, releasing TaskOutput waiters. The
// caller holds mu and has just moved the task off running, so per task the
// close runs exactly once — whichever terminal transition wins the race, the
// losers see a non-running status and never reach here. A bare task without a
// channel (unit tests) is tolerated, like the nil cancel in stop.
func (t *backgroundTask) signalDone() {
	if t.done != nil {
		close(t.done)
	}
}

// setCancel stores the cancellation handle under the mutex; taskStop reads it
// from another goroutine.
func (t *backgroundTask) setCancel(cancel context.CancelFunc) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cancel = cancel
}

// stop cancels the task and marks it stopped in one critical section, so a
// concurrent completion cannot interleave. It records who stopped the task
// and reports whether this call performed the terminal transition (false
// when the task had already finished on its own).
func (t *backgroundTask) stop(by tools.StopOrigin) bool {
	t.mu.Lock()
	if t.cancel != nil {
		t.cancel()
	}
	if t.status == TaskRunning {
		t.stoppedBy = by
	}
	moved := t.finishIfRunningLocked(TaskStopped, "")
	t.mu.Unlock()
	t.fireChange(moved)
	return moved
}

// fireChange invokes the change callback after a terminal transition, with
// no lock held (the callback may read the manager and this task).
func (t *backgroundTask) fireChange(moved bool) {
	if moved && t.onChange != nil {
		t.onChange()
	}
}

// info snapshots the task's lifecycle facts.
func (t *backgroundTask) info() BackgroundTaskInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.infoLocked()
}

// infoLocked is info for callers already holding mu.
func (t *backgroundTask) infoLocked() BackgroundTaskInfo {
	return BackgroundTaskInfo{
		ID:          t.ID,
		Session:     t.session,
		Description: t.Description,
		Subagent:    t.subagent,
		Status:      t.status,
		StoppedBy:   t.stoppedBy,
		StartedAt:   t.startedAt,
		EndedAt:     t.endedAt,
	}
}

// completion renders the completion body handed to the notify callback and
// reports who stopped the task ("" unless it was stopped), mirroring
// backgroundShell.completion() (internal/tools/background.go): id, final
// status, subject, and the report tail bounded by tools.NotificationOutputCap
// so a chatty report cannot flood the context. The first line is
// stop-attributed (PM §4.6): a user stop says who did it, everything else
// keeps the honest status line. The body carries no wrapper tags — the queue
// tag the agent wraps around this text is the single
// <background-task-completed> wrapper the model sees. The subject line (the
// model-facing description) names the task; the full prompt deliberately
// stays out. A stopped task carries no report — stop leaves no final report
// behind.
func (t *backgroundTask) completion() (text string, stoppedBy tools.StopOrigin) {
	t.mu.Lock()
	status, final, stoppedBy := t.status, t.final, t.stoppedBy
	t.mu.Unlock()
	report := final
	if len(report) > tools.NotificationOutputCap {
		report = "…\n" + report[len(report)-tools.NotificationOutputCap:]
	}
	var b strings.Builder
	if status == TaskStopped && stoppedBy == tools.StopByUser {
		fmt.Fprintf(&b, "Background task %s was stopped by the user: %s\n", t.ID, t.Subject)
	} else {
		fmt.Fprintf(&b, "Background task %s finished (%s): %s\n", t.ID, status, t.Subject)
	}
	if report != "" {
		fmt.Fprintf(&b, "Report (tail):\n%s\n", strings.TrimRight(report, "\n"))
	}
	return b.String(), stoppedBy
}

// TaskManager holds all background tasks for a session.
type TaskManager struct {
	mu       sync.Mutex
	tasks    map[string]*backgroundTask
	next     int
	notify   func(session, text string, stoppedBy tools.StopOrigin)
	onChange func(session string)
}

func newTaskManager() *TaskManager {
	return &TaskManager{tasks: map[string]*backgroundTask{}}
}

// maxBackgroundTasks caps concurrently running background tasks.
const maxBackgroundTasks = 16

func (m *TaskManager) start(ctx context.Context, subject, description, subagent string) (*backgroundTask, error) {
	m.mu.Lock()
	running := 0
	for _, t := range m.tasks {
		if st, _, _ := t.snapshot(); st == TaskRunning {
			running++
		}
	}
	if running >= maxBackgroundTasks {
		m.mu.Unlock()
		return nil, fmt.Errorf("background task limit reached (%d running): wait or stop some with TaskStop", maxBackgroundTasks)
	}
	m.next++
	onChange := m.onChange
	t := &backgroundTask{
		ID:          fmt.Sprintf("task-%d", m.next),
		Subject:     subject,
		Description: description,
		subagent:    subagent,
		session:     sessionFromCtx(ctx),
		startedAt:   time.Now(),
		status:      TaskRunning,
		done:        make(chan struct{}),
		exited:      make(chan struct{}),
	}
	if onChange != nil {
		session := t.session
		t.onChange = func() { onChange(session) }
	}
	m.tasks[t.ID] = t
	m.mu.Unlock()
	if onChange != nil {
		onChange(t.session)
	}
	return t, nil
}

// SetNotify installs the completion callback. It fires once per finished
// task as fn(session, text, stoppedBy), where session is the starting run's
// session id ("" outside a run scope), text is the rendered completion
// notification and stoppedBy names who stopped the task ("" unless it was
// stopped — the quiet/attribution signal, D1). It is called in the task's
// run goroutine; it must not block.
func (m *TaskManager) SetNotify(fn func(session, text string, stoppedBy tools.StopOrigin)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notify = fn
}

// SetOnChange installs the change callback the activity seam subscribes to.
// It fires synchronously on task start and on the terminal transition
// (completion, failure or stop), with the owner session id; it must not
// block. Tasks started before the call keep the callback that was installed
// when they started.
func (m *TaskManager) SetOnChange(fn func(session string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onChange = fn
}

// notifyDone delivers t's completion notification through the installed
// callback (a no-op without one). Called from the task's run goroutine once
// the task has reached its terminal state — completed or stopped alike, so a
// stopped task is never silently dropped — with the stop attribution so the
// queueing side can keep user stops Quiet (D1). It also prunes the session's
// finished records (F4): this is the one hook every goroutine-driven
// terminal transition passes through.
func (m *TaskManager) notifyDone(t *backgroundTask) {
	m.mu.Lock()
	fn := m.notify
	m.mu.Unlock()
	if fn != nil {
		text, stoppedBy := t.completion()
		fn(t.session, text, stoppedBy)
	}
	m.pruneFinished(t.session)
}

// RunningCount reports running background tasks (for /api/stats).
func (m *TaskManager) RunningCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		if st, _, _ := t.snapshot(); st == TaskRunning {
			n++
		}
	}
	return n
}

func (m *TaskManager) get(id string) (*backgroundTask, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	return t, ok
}

// lookup returns the task with id when session may access it. A task owned
// by another scoped session answers exactly like an unknown id
// (tracing.VisibleTo), so callers cannot probe for foreign tasks' existence.
func (m *TaskManager) lookup(session, id string) (*backgroundTask, error) {
	m.mu.Lock()
	t := m.tasks[id]
	m.mu.Unlock()
	if t == nil || !tracing.VisibleTo(t.session, session) {
		return nil, ErrTaskNotFound
	}
	return t, nil
}

// visible returns the tasks a run in session can see, in numeric id order
// (task-2 before task-10): everything for the unscoped session "" (the
// TUI/REPL single-session case), otherwise the unscoped tasks plus the
// session's own. Finished records are pruned per session (F4), so the live
// map — not the historical id counter — is walked; ids are minted from a
// monotonic counter and never reused.
func (m *TaskManager) visible(session string) []*backgroundTask {
	m.mu.Lock()
	out := make([]*backgroundTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		if tracing.VisibleTo(t.session, session) {
			out = append(out, t)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b *backgroundTask) int { return cmpTaskID(a.ID, b.ID) })
	return out
}

// cmpTaskID orders task ids numerically (task-2 before task-10), falling
// back to lexical order for anything off the counter's scheme.
func cmpTaskID(a, b string) int {
	na, ea := strconv.Atoi(strings.TrimPrefix(a, "task-"))
	nb, eb := strconv.Atoi(strings.TrimPrefix(b, "task-"))
	if ea == nil && eb == nil {
		return cmp.Compare(na, nb)
	}
	return strings.Compare(a, b)
}

// pruneFinished caps the session's finished task records at
// tools.MaxFinishedRecordsPerSession, dropping the OLDEST finished records
// first (F4); running records are always kept. Called from the terminal
// transitions' manager hooks — notifyDone (the run goroutine's post-terminal
// path), StopFor and StopAll — so records stay bounded without new starts.
func (m *TaskManager) pruneFinished(session string) {
	type fin struct {
		id    string
		ended time.Time
		num   int
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var fins []fin
	for id, t := range m.tasks {
		if t.session != session {
			continue
		}
		info := t.info() // m.mu → t.mu, the managers' established order
		if info.Status == TaskRunning {
			continue // running records are always kept
		}
		num, err := strconv.Atoi(strings.TrimPrefix(id, "task-"))
		if err != nil {
			continue
		}
		fins = append(fins, fin{id: id, ended: info.EndedAt, num: num})
	}
	if len(fins) <= tools.MaxFinishedRecordsPerSession {
		return
	}
	slices.SortFunc(fins, func(a, b fin) int {
		if c := a.ended.Compare(b.ended); c != 0 {
			return c
		}
		return cmp.Compare(a.num, b.num)
	})
	for _, f := range fins[:len(fins)-tools.MaxFinishedRecordsPerSession] {
		delete(m.tasks, f.id)
	}
}

// DropSession removes every record the session owns, finished or running
// (F4): the activity seam's Release calls it after stopping the session's
// running tasks — their goroutines finish invisibly, late completions are
// already silenced for a released session. It returns how many records
// were removed. (Exported to satisfy activity.Tasks; the type itself stays
// package-internal.)
func (m *TaskManager) DropSession(session string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, t := range m.tasks {
		if t.session == session {
			delete(m.tasks, id)
			n++
		}
	}
	return n
}

// ListFor returns snapshots of the background tasks a run in session can
// see, in numeric id order.
func (m *TaskManager) ListFor(session string) []BackgroundTaskInfo {
	tasks := m.visible(session)
	out := make([]BackgroundTaskInfo, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, t.info())
	}
	return out
}

// InfoFor returns a snapshot of one background task, when session may see
// it. Unknown and foreign ids both return ErrTaskNotFound.
func (m *TaskManager) InfoFor(session, id string) (BackgroundTaskInfo, error) {
	t, err := m.lookup(session, id)
	if err != nil {
		return BackgroundTaskInfo{}, err
	}
	return t.info(), nil
}

// TailFor returns at most the last maxBytes bytes of the task's buffered
// output plus the truncated flag and the full byte count, when session may
// see the task. The cut point is backed off to a UTF-8 rune boundary so a
// multibyte character is never split; maxBytes <= 0 returns the whole
// buffer. Mirrors tools.BackgroundShells.TailFor.
func (m *TaskManager) TailFor(session, id string, maxBytes int) (tail string, truncated bool, total int, info BackgroundTaskInfo, err error) {
	t, err := m.lookup(session, id)
	if err != nil {
		return "", false, 0, BackgroundTaskInfo{}, err
	}
	t.mu.Lock()
	out := strings.Join(t.output, "\n")
	info = t.infoLocked()
	t.mu.Unlock()
	total = len(out)
	if maxBytes <= 0 || total <= maxBytes {
		return out, false, total, info, nil
	}
	tail = out[total-maxBytes:]
	// A leading continuation byte means the first character straddles the
	// cut; drop its partial bytes so the tail starts on a rune boundary.
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return tail, true, total, info, nil
}

// StopFor stops a running task on behalf of by (model or user), recording
// the stop attribution, when session may see it. Stopping an
// already-finished task changes nothing: it reports alreadyFinished=true
// with the unchanged snapshot. A stop is a terminal transition, so the
// session's finished records are pruned here too (F4).
func (m *TaskManager) StopFor(session, id string, by tools.StopOrigin) (info BackgroundTaskInfo, alreadyFinished bool, err error) {
	t, err := m.lookup(session, id)
	if err != nil {
		return BackgroundTaskInfo{}, false, err
	}
	moved := t.stop(by)
	m.pruneFinished(t.session)
	if !moved {
		return t.info(), true, nil
	}
	return t.info(), false, nil
}

// taskStopSettleBound is how long StopAll waits, after stopping, for the
// stopped subagents' goroutines to return. A cancelled subagent ends on its
// ctx (no signal escalation is involved, unlike the shells' KillAll), so the
// bound only covers a model round-trip or tool teardown already in flight.
// Bounded so shutdown — and tests — can never hang on an unresponsive run.
const taskStopSettleBound = 5 * time.Second

// StopAll stops every running task on behalf of by — shutdown cleanup
// (Agent.Close), where session scoping no longer matters because the whole
// manager is going away. Finished tasks keep their recorded state (each
// session's finished records are pruned back under their cap, F4, since an
// SDK host keeps living past Close). Like BackgroundShells.KillAll it then
// waits up to taskStopSettleBound for the stopped tasks' run goroutines to
// settle: background subagents are detached from every context (D3), so
// without this a host that keeps living past Close — the SDK — would carry
// orphaned runs still spending model calls.
func (m *TaskManager) StopAll(by tools.StopOrigin) {
	m.mu.Lock()
	running := make([]*backgroundTask, 0, len(m.tasks))
	sessions := map[string]bool{}
	for _, t := range m.tasks {
		sessions[t.session] = true
		if st, _, _ := t.snapshot(); st == TaskRunning {
			running = append(running, t)
		}
	}
	m.mu.Unlock()
	for _, t := range running {
		t.stop(by)
	}
	for session := range sessions {
		m.pruneFinished(session)
	}
	// Wait out the settle window: once a task's exited channel closes, its
	// goroutine — and any work it still had in flight — is done.
	deadline := time.Now().Add(taskStopSettleBound)
	for _, t := range running {
		if t.exited == nil {
			continue // bare task without a goroutine (unit tests)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return
		}
		timer := time.NewTimer(remaining)
		select {
		case <-t.exited:
			timer.Stop()
		case <-timer.C:
			// Settle bound elapsed; stay bounded rather than block shutdown.
			return
		}
	}
}
