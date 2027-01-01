package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// Given a two-task chain with an event recorder, When Run settles, Then
// the lifecycle starts with the node list, every node passes running then
// settled, and the run closes settled with the report.
func TestRunEmitsLifecycle(t *testing.T) {
	var events []Event
	ft := newFakeTasks()
	ft.answers["one"] = "first"
	ft.answers["two"] = "second"
	g := Graph{
		Name: "lifecycle",
		Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "w1"}, Prompt: "one"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "w2"}, Prompt: "two"},
			{ID: "out", Type: NodeReport, Text: "{{a}}/{{b}}"},
		},
		Edges: []Edge{{From: "a", To: "b"}, {From: "b", To: "out"}},
	}
	res, err := Run(context.Background(), g, Options{
		Task:    ft.exec,
		OnEvent: func(ev Event) { events = append(events, ev) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report != "first/second" {
		t.Fatalf("report = %q", res.Report)
	}
	if len(events) == 0 || events[0].Kind != EvRunStarted {
		t.Fatalf("first event = %+v, want run_started", firstOr(events))
	}
	start := events[0]
	if len(start.Nodes) != 3 || start.Nodes[0].Label != "w1" || start.Nodes[2].Label != "report" {
		t.Fatalf("initial nodes = %+v", start.Nodes)
	}
	states := map[string][]string{}
	for _, ev := range events[1:] {
		if ev.Kind == EvNode {
			states[ev.Node] = append(states[ev.Node], ev.NodeState)
		}
	}
	for _, id := range []string{"a", "b", "out"} {
		if len(states[id]) < 2 || states[id][0] != NodeRunning || states[id][len(states[id])-1] != NodeSettled {
			t.Fatalf("node %s states = %v", id, states[id])
		}
	}
	last := events[len(events)-1]
	if last.Kind != EvRunSettled || last.Detail != "first/second" {
		t.Fatalf("last event = %+v, want run_settled with the report", last)
	}
}

// Given a failing task, When Run fails, Then the failing node reports
// failed and the run closes run_failed with the error.
func TestRunEmitsFailure(t *testing.T) {
	var events []Event
	g := Graph{
		Name:  "boom",
		Nodes: []Node{{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"}},
	}
	_, err := Run(context.Background(), g, Options{
		Task:    func(context.Context, TaskRequest) (TaskResult, error) { return TaskResult{}, errBoom },
		OnEvent: func(ev Event) { events = append(events, ev) },
	})
	if err == nil {
		t.Fatal("run should fail")
	}
	var nodeFailed, runFailed bool
	for _, ev := range events {
		if ev.Kind == EvNode && ev.NodeState == NodeFailed && ev.Node == "a" {
			nodeFailed = true
		}
		if ev.Kind == EvRunFailed && strings.Contains(ev.Detail, "boom") {
			runFailed = true
		}
	}
	if !nodeFailed || !runFailed {
		t.Fatalf("nodeFailed=%v runFailed=%v events=%+v", nodeFailed, runFailed, events)
	}
}

// Given events folded into the registry, When the snapshot is read, Then
// the card sees the node list, live state transitions, and the settled
// report.
func TestStatusesFold(t *testing.T) {
	st := NewStatuses()
	st.Fold("s1", Event{Kind: EvRunStarted, RunID: "wf-1", Name: "g", Nodes: []NodeStatus{
		{ID: "a", Type: NodeTask, Label: "w"},
		{ID: "out", Type: NodeReport, Label: "report"},
	}})
	st.Fold("s1", Event{Kind: EvNode, Node: "a", NodeState: NodeRunning})
	snap, ok := st.Get("s1")
	if !ok || snap.State != "running" || snap.Total != 2 || snap.Settled != 0 {
		t.Fatalf("snapshot = %+v ok=%v", snap, ok)
	}
	if snap.Nodes[0].State != NodeRunning {
		t.Fatalf("node a state = %q", snap.Nodes[0].State)
	}
	st.Fold("s1", Event{Kind: EvNode, Node: "a", NodeState: NodeSettled})
	st.Fold("s1", Event{Kind: EvNode, Node: "out", NodeState: NodeSettled})
	st.Fold("s1", Event{Kind: EvRunSettled, Detail: "done text"})
	snap, _ = st.Get("s1")
	if snap.Settled != 2 || snap.State != "settled" || snap.Report != "done text" {
		t.Fatalf("settled snapshot = %+v", snap)
	}
	// Another session's card sees nothing.
	if _, ok := st.Get("s2"); ok {
		t.Fatal("unknown session should miss")
	}
}

// Given the WorkflowRun tool inside a session-scoped ctx, When it runs a
// graph, Then ActiveStatuses carries the session's snapshot.
func TestRunToolFeedsStatuses(t *testing.T) {
	resetActiveStatuses(t)
	inv := Invoker(func(_ context.Context, _ []messages.Message, _ string) ([]messages.Message, error) {
		return []messages.Message{messages.AI(`{"files":["a"]}`)}, nil
	})
	h := NewHandles()
	h.Bind(inv, nil, nil, nil, t.TempDir())
	tool := RunTool(h)
	graph := `{"name":"card","nodes":[
		{"id":"s","type":"task","agent":{"name":"surveyor"},"prompt":"list","schema":{"fields":{"files":{"type":"array"}}}},
		{"id":"out","type":"report","text":"n {{s}}"}],
		"edges":[{"from":"s","to":"out"}]}`
	ctx := withSessionScope(t.Context(), "sess-7")
	res, err := tool.Invoke(ctx, map[string]any{"graph": graph})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "n ") {
		t.Fatalf("content = %q", res.Content)
	}
	snap, ok := ActiveStatuses().Get("sess-7")
	if !ok || snap.State != "settled" || len(snap.Nodes) != 2 || snap.Report == "" {
		raw, _ := json.Marshal(snap)
		t.Fatalf("snapshot ok=%v state=%s nodes=%d report=%q (%s)", ok, snap.State, len(snap.Nodes), snap.Report, raw)
	}
}

func firstOr(events []Event) Event {
	if len(events) > 0 {
		return events[0]
	}
	return Event{}
}

var errBoom = &boomError{}

type boomError struct{}

func (*boomError) Error() string { return "boom" }
