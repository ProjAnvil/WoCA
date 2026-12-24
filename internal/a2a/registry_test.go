package a2a

import (
	"context"
	"strings"
	"testing"

	enginea2a "github.com/projanvil/woca/engine/a2a"
	"github.com/rs/zerolog"
)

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
