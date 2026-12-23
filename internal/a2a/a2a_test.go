package a2a

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/rs/zerolog"
)

// fakeHost is an in-memory Host for executor semantics tests.
type fakeHost struct {
	mu sync.Mutex

	workspaces []string
	sessions   map[string]string // contextID -> sessionID
	nextID     int
	queued     []string // sessionIDs that received a delegation
	statuses   map[string]string
	replies    map[string]string
}

func newFakeHost(workspaces ...string) *fakeHost {
	return &fakeHost{
		workspaces: workspaces,
		sessions:   map[string]string{},
		statuses:   map[string]string{},
		replies:    map[string]string{},
	}
}

func (f *fakeHost) Workspaces() []string { return f.workspaces }
func (f *fakeHost) WorkspaceName(ws string) string {
	if i := strings.LastIndex(ws, "/"); i >= 0 {
		return ws[i+1:]
	}
	return ws
}
func (f *fakeHost) WorkspaceOfSession(string) string { return "" }

func (f *fakeHost) EnsureSideSession(_ context.Context, _, contextID, _, _ string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sid, ok := f.sessions[contextID]; ok {
		return sid, false, nil
	}
	f.nextID++
	sid := "sess-" + string(rune('0'+f.nextID))
	f.sessions[contextID] = sid
	return sid, true, nil
}

func (f *fakeHost) QueueDelegation(sessionID, _, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queued = append(f.queued, sessionID)
}

func (f *fakeHost) SessionStatus(_ context.Context, sessionID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses[sessionID]
}

func (f *fakeHost) LastReply(_ context.Context, sessionID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.replies[sessionID]
}

func (f *fakeHost) CancelSessionRun(string) {}

// drain consumes an executor sequence to its end, returning the task events
// and the first error. Error frames carry no task event (the executor
// contract: an error before the first event means refusal).
func drain(seq iter.Seq2[enginea2a.TaskEvent, error]) ([]enginea2a.TaskEvent, error) {
	var events []enginea2a.TaskEvent
	var firstErr error
	for ev, err := range seq {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		events = append(events, ev)
	}
	return events, firstErr
}

// Given a fake host with two workspaces whose session is running and flips
// to idle (with a reply) just after the first poll, When the in-process
// executor handles a delegation for /srv/lib, Then exactly one delegation
// is queued and the events run submitted (with a context ID), working, and
// completed, carrying the status message and a "/srv/lib|"-prefixed task ID.
func TestInprocDelegationFlow(t *testing.T) {
	host := newFakeHost("/srv/app", "/srv/lib")
	host.statuses["sess-1"] = "running"
	// Flip to idle after the first poll observes running: the poller must
	// pass through working before completing.
	go func() {
		<-time.After(pollInterval)
		host.mu.Lock()
		host.replies["sess-1"] = "review finished: 2 findings"
		host.statuses["sess-1"] = ""
		host.mu.Unlock()
	}()

	exec := NewInproc(host, zerolog.Nop())
	events, err := drain(exec.Handle(context.Background(), &enginea2a.TaskRequest{
		Caller:   "workspace:app",
		Message:  "review the diff",
		Metadata: map[string]string{"workspace": "/srv/lib"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(host.queued) != 1 {
		t.Fatalf("delegations queued = %d", len(host.queued))
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Task.State != enginea2a.TaskSubmitted || events[0].Task.ContextID == "" {
		t.Fatalf("first event = %+v", events[0])
	}
	if events[1].Task.State != enginea2a.TaskWorking {
		t.Fatalf("second event = %+v", events[1])
	}
	last := events[2].Task
	if last.State != enginea2a.TaskCompleted || last.StatusMessage != "review finished: 2 findings" {
		t.Fatalf("terminal = %+v", last)
	}
	if !strings.HasPrefix(last.ID, "/srv/lib|") {
		t.Fatalf("task id = %q", last.ID)
	}
}

// Given an in-process executor over a fake host, When a first delegation
// completes and a second delegation reuses its context ID, Then the same
// session serves both (the host holds only one session) and the context ID
// is stable across responses.
func TestInprocContextReuse(t *testing.T) {
	host := newFakeHost("/srv/a", "/srv/b")
	exec := NewInproc(host, zerolog.Nop())
	req := &enginea2a.TaskRequest{
		Caller:   "c",
		Message:  "m",
		Metadata: map[string]string{"workspace": "/srv/b"},
	}
	// First delegation: completes immediately (no status row).
	events, err := drain(exec.Handle(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	firstCtx := events[0].Task.ContextID

	// Second delegation carrying the same context: same session, no new one.
	req.ContextID = firstCtx
	events, err = drain(exec.Handle(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	if events[0].Task.ContextID != firstCtx {
		t.Fatalf("context drifted: %q vs %q", events[0].Task.ContextID, firstCtx)
	}
	if len(host.sessions) != 1 {
		t.Fatalf("sessions = %v", host.sessions)
	}
}

// Given a host whose session status is "awaiting", When the in-process
// executor handles a delegation, Then the final task state is
// input-required with a non-empty status message.
func TestInprocInputRequired(t *testing.T) {
	host := newFakeHost("/srv/a")
	host.statuses["sess-1"] = "awaiting"
	exec := NewInproc(host, zerolog.Nop())
	events, err := drain(exec.Handle(context.Background(), &enginea2a.TaskRequest{
		Metadata: map[string]string{"workspace": "/srv/a"},
		Message:  "m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1].Task
	if last.State != enginea2a.TaskInputRequired {
		t.Fatalf("state = %s", last.State)
	}
	if last.StatusMessage == "" {
		t.Fatal("input-required without a status message")
	}
}

// Given an in-process executor, When a request names no workspace, Then it
// fails with "unknown workspace" and yields no events; when the workspace
// is given as display name or path ("a" or "/srv/a"), Then both spellings
// resolve and the task ID carries the "/srv/a|" prefix.
func TestInprocMissingWorkspace(t *testing.T) {
	host := newFakeHost("/srv/a")
	exec := NewInproc(host, zerolog.Nop())
	events, err := drain(exec.Handle(context.Background(), &enginea2a.TaskRequest{Message: "m"}))
	if err == nil || !strings.Contains(err.Error(), "unknown workspace") {
		t.Fatalf("err = %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("events = %+v", events)
	}

	// Name resolution: display name and path both land on the path.
	for _, spelling := range []string{"a", "/srv/a"} {
		events, err = drain(exec.Handle(context.Background(), &enginea2a.TaskRequest{
			Message:  "m",
			Metadata: map[string]string{"workspace": spelling},
		}))
		if err != nil {
			t.Fatalf("spelling %q: err = %v", spelling, err)
		}
		if id := events[len(events)-1].Task.ID; !strings.HasPrefix(id, "/srv/a|") {
			t.Fatalf("spelling %q: task id = %q", spelling, id)
		}
	}
}

// Given a request with context ID "c1", When the executor handles it for
// workspace /srv/a, Then the task ID is the "workspace|context" pair
// "/srv/a|c1" (the shape Cancel parses back apart).
func TestTaskIDShape(t *testing.T) {
	// The task id is workspace|context — Cancel parses it back apart.
	host := newFakeHost("/srv/a")
	exec := NewInproc(host, zerolog.Nop())
	events, err := drain(exec.Handle(context.Background(), &enginea2a.TaskRequest{
		ContextID: "c1",
		Message:   "m",
		Metadata:  map[string]string{"workspace": "/srv/a"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if id := events[0].Task.ID; id != "/srv/a|c1" {
		t.Fatalf("task id = %q", id)
	}
}

// Given a caller and a multi-line message, When delegationTitle renders
// them, Then the title is "caller: first line" only; when the caller is
// empty and the message is long, Then the title is truncated to at most 49
// runes.
func TestDelegationTitle(t *testing.T) {
	got := delegationTitle("workspace:app", "do the thing\nand more")
	if got != "workspace:app: do the thing" {
		t.Fatalf("title = %q", got)
	}
	long := delegationTitle("", strings.Repeat("x", 100))
	if len([]rune(long)) > 40+9 {
		t.Fatalf("long title not truncated: %q", long)
	}
}

// Given a registry over a host with two workspaces, When Match runs with
// an empty filter, Then every workspace gets a card with the default
// "workspace" skill; when filtered by "lib" or "nope", Then exactly the
// matching card (or none) is returned.
func TestRegistryDefaultsAndMatch(t *testing.T) {
	host := newFakeHost("/srv/app", "/srv/lib")
	reg := NewRegistry(host)
	cards := reg.Match("")
	if len(cards) != 2 {
		t.Fatalf("cards = %d", len(cards))
	}
	var app enginea2a.AgentCard
	for _, c := range cards {
		if c.Name == "app" {
			app = c
		}
	}
	if app.Name != "app" || len(app.Skills) != 1 || app.Skills[0].ID != "workspace" {
		t.Fatalf("app card = %+v", app)
	}
	if got := reg.Match("lib"); len(got) != 1 || got[0].Name != "lib" {
		t.Fatalf("match(lib) = %+v", got)
	}
	if got := reg.Match("nope"); len(got) != 0 {
		t.Fatalf("match(nope) = %+v", got)
	}
}

// Given a fleet executor with an empty capability, When a task arrives,
// Then it is refused with no events; given a stored capability but no
// workspace selector, Then the refusal names metadata.workspace; given a
// selector that resolves, Then the task forwards to the in-process
// executor and completes.
func TestFleetExecutorRequiresWorkspace(t *testing.T) {
	cap0 := &enginea2a.Capability{}
	// Empty capability: refused before any task.
	events, err := drain((&fleetExecutor{cap: cap0, log: zerolog.Nop()}).Handle(context.Background(), &enginea2a.TaskRequest{Message: "m"}))
	if err == nil || len(events) != 0 {
		t.Fatalf("err = %v events = %d", err, len(events))
	}

	// Stored capability, missing selector: explicit refusal.
	host := newFakeHost("/srv/app")
	exec := NewInproc(host, zerolog.Nop())
	cap1 := &enginea2a.Capability{}
	cap1.Store(exec, []enginea2a.AgentCard{{Name: "app"}})
	events, err = drain((&fleetExecutor{cap: cap1, log: zerolog.Nop()}).Handle(context.Background(), &enginea2a.TaskRequest{Message: "m"}))
	if err == nil || !strings.Contains(err.Error(), "metadata.workspace") {
		t.Fatalf("err = %v", err)
	}
	_ = events

	// Stored capability with a selector that resolves: forwarded to the
	// in-process executor (completes immediately on the fake host).
	events, err = drain((&fleetExecutor{cap: cap1, log: zerolog.Nop()}).Handle(context.Background(), &enginea2a.TaskRequest{
		Message:  "m",
		Metadata: map[string]string{"workspace": "app"},
	}))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	last := events[len(events)-1].Task
	if last.State != enginea2a.TaskCompleted {
		t.Fatalf("state = %s", last.State)
	}
}
