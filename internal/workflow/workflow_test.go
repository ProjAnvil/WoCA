package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTasks answers each prompt from a scripted table and counts calls.
type fakeTasks struct {
	mu      sync.Mutex
	answers map[string]any // prompt -> answer
	errors  map[string]error
	calls   map[string]int
	order   []string
}

func newFakeTasks() *fakeTasks {
	return &fakeTasks{answers: map[string]any{}, errors: map[string]error{}, calls: map[string]int{}}
}

func (f *fakeTasks) exec(_ context.Context, req TaskRequest) (TaskResult, error) {
	f.mu.Lock()
	f.calls[req.Prompt]++
	f.order = append(f.order, req.Prompt)
	ans, hasAns := f.answers[req.Prompt]
	err := f.errors[req.Prompt]
	f.mu.Unlock()
	if err != nil {
		return TaskResult{}, err
	}
	if !hasAns {
		return TaskResult{}, fmt.Errorf("no scripted answer for %q", req.Prompt)
	}
	return TaskResult{Value: ans}, nil
}

func (f *fakeTasks) count(prompt string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[prompt]
}

// Given a small valid graph, When Validate runs, Then no problems are
// reported; the deliberately broken variants each surface their problem.
func TestValidateGraph(t *testing.T) {
	good := Graph{
		Name: "review",
		Nodes: []Node{
			{ID: "survey", Type: NodeTask, Agent: &AgentSpec{Name: "surveyor"}, Prompt: "list files",
				Schema: &Schema{Fields: map[string]Field{"files": {Type: "array"}}}},
			{ID: "review", Type: NodeTask, Agent: &AgentSpec{Name: "rev-{{item}}"}, Prompt: "review {{item}}"},
			{ID: "done", Type: NodeReport, Text: "{{survey}} and {{review}}"},
		},
		Edges: []Edge{
			{From: "survey", To: "review", Type: EdgeFan, Over: "files"},
			{From: "review", To: "done"},
		},
	}
	if errs := Validate(good); len(errs) != 0 {
		t.Fatalf("valid graph reported problems: %v", errs)
	}

	bad := []Graph{
		{Name: "dup", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "y"}, Prompt: "p"},
		}},
		{Name: "fan-from-command", Nodes: []Node{
			{ID: "c", Type: NodeCommand, Command: &CommandSpec{Cmd: "ls"}},
			{ID: "t", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
		}, Edges: []Edge{{From: "c", To: "t", Type: EdgeFan, Over: "files"}}},
		{Name: "fan-two-incoming", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "t", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
		}, Edges: []Edge{
			{From: "a", To: "t", Type: EdgeFan, Over: "files"},
			{From: "b", To: "t"},
		}},
		{Name: "two-reports", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "r1", Type: NodeReport, Text: "one"},
			{ID: "r2", Type: NodeReport, Text: "two"},
		}, Edges: []Edge{{From: "a", To: "r1"}, {From: "a", To: "r2"}}},
		{Name: "unbounded-cycle", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
		}, Edges: []Edge{
			{From: "a", To: "b"},
			{From: "b", To: "a"},
		}},
		{Name: "bad-predicate", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "p"},
		}, Edges: []Edge{
			{From: "a", To: "b", Type: EdgeCond, When: &Predicate{Path: "x", Op: "wat", Value: 1}},
		}},
		{Name: "persona-drift", Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "j", Persona: "one"}, Prompt: "p"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "j", Persona: "two"}, Prompt: "p"},
		}, Edges: []Edge{{From: "a", To: "b"}}},
	}
	for _, g := range bad {
		if errs := Validate(g); len(errs) == 0 {
			t.Errorf("Validate(%s) should report problems", g.Name)
		}
	}
}

// Given a linear task→command→report chain, When Run executes it, Then
// the command's exit code reaches the report template and every node's
// result is carried in Nodes.
func TestRunLinearChain(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["grade it"] = map[string]any{"score": 42}
	cmdCalls := 0
	g := Graph{
		Name: "chain",
		Nodes: []Node{
			{ID: "grade", Type: NodeTask, Agent: &AgentSpec{Name: "grader"}, Prompt: "grade it",
				Schema: &Schema{Fields: map[string]Field{"score": {Type: "number"}}}},
			{ID: "check", Type: NodeCommand, Command: &CommandSpec{Cmd: "make", Args: []string{"check"}}},
			{ID: "out", Type: NodeReport, Text: "score {{grade.score}} exit {{check.exitCode}}"},
		},
		Edges: []Edge{{From: "grade", To: "check"}, {From: "check", To: "out"}},
	}
	res, err := Run(context.Background(), g, Options{
		Task: ft.exec,
		Command: func(_ context.Context, req CommandRequest) (CommandResult, error) {
			cmdCalls++
			if req.Cmd != "make" || len(req.Args) != 1 || req.Args[0] != "check" {
				return CommandResult{}, fmt.Errorf("unexpected command %q %v", req.Cmd, req.Args)
			}
			return CommandResult{ExitCode: 0, Stdout: "ok"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report != "score 42 exit 0" {
		t.Fatalf("report = %q", res.Report)
	}
	if cmdCalls != 1 {
		t.Fatalf("command ran %d times", cmdCalls)
	}
}

// Given a fan-out over a task's structured result, When Run executes it,
// Then one instance runs per item with {{item}} bound in prompt and agent
// name, the aggregate preserves order, and the report joins it.
func TestRunFanOutOverResult(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["list them"] = map[string]any{"files": []any{"a.go", "b.go", "c.go"}}
	ft.answers["review a.go"] = map[string]any{"verdict": "clean"}
	ft.answers["review b.go"] = map[string]any{"verdict": "bug"}
	ft.answers["review c.go"] = map[string]any{"verdict": "clean"}
	var agents []string
	var mu sync.Mutex
	g := Graph{
		Name: "fan",
		Nodes: []Node{
			{ID: "survey", Type: NodeTask, Agent: &AgentSpec{Name: "surveyor"}, Prompt: "list them",
				Schema: &Schema{Fields: map[string]Field{"files": {Type: "array"}}}},
			{ID: "review", Type: NodeTask, Agent: &AgentSpec{Name: "rev-{{item}}"}, Prompt: "review {{item}}",
				Schema: &Schema{Fields: map[string]Field{"verdict": {Type: "enum", Enum: []string{"clean", "bug"}}}}},
			{ID: "out", Type: NodeReport, Text: "results {{review}}"},
		},
		Edges: []Edge{
			{From: "survey", To: "review", Type: EdgeFan, Over: "files"},
			{From: "review", To: "out"},
		},
	}
	res, err := Run(context.Background(), g, Options{Task: func(ctx context.Context, req TaskRequest) (TaskResult, error) {
		mu.Lock()
		agents = append(agents, req.Agent)
		mu.Unlock()
		return ft.exec(ctx, req)
	}})
	if err != nil {
		t.Fatal(err)
	}
	agg, ok := res.Nodes["review"].([]any)
	if !ok || len(agg) != 3 {
		t.Fatalf("review aggregate = %#v", res.Nodes["review"])
	}
	if agg[0].(map[string]any)["verdict"] != "clean" || agg[1].(map[string]any)["verdict"] != "bug" {
		t.Fatalf("aggregate order broken: %#v", agg)
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]bool{"surveyor": false, "rev-a.go": false, "rev-b.go": false, "rev-c.go": false}
	for _, a := range agents {
		if _, ok := want[a]; !ok {
			t.Fatalf("unexpected agent name %q", a)
		}
		want[a] = true
	}
	for a, seen := range want {
		if !seen {
			t.Fatalf("agent %q never ran", a)
		}
	}
}

// Given a cond branch on a command's exit code, When the command fails,
// Then the fix path runs and the skip path stays unexecuted.
func TestRunCondBranch(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["fix it"] = "fixed"
	ft.answers["celebrate"] = "shipped"
	g := Graph{
		Name: "branch",
		Nodes: []Node{
			{ID: "test", Type: NodeCommand, Command: &CommandSpec{Cmd: "make", Args: []string{"test"}}},
			{ID: "fix", Type: NodeTask, Agent: &AgentSpec{Name: "fixer"}, Prompt: "fix it"},
			{ID: "ship", Type: NodeTask, Agent: &AgentSpec{Name: "shipper"}, Prompt: "celebrate"},
			{ID: "out", Type: NodeReport, Text: "{{fix}}"},
		},
		Edges: []Edge{
			{From: "test", To: "fix", Type: EdgeCond, When: &Predicate{Path: "exitCode", Op: "ne", Value: 0}},
			{From: "test", To: "ship", Type: EdgeCond, When: &Predicate{Path: "exitCode", Op: "eq", Value: 0}},
			{From: "fix", To: "out"},
		},
	}
	res, err := Run(context.Background(), g, Options{
		Task: ft.exec,
		Command: func(_ context.Context, _ CommandRequest) (CommandResult, error) {
			return CommandResult{ExitCode: 2, Stderr: "boom"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report != "fixed" {
		t.Fatalf("report = %q, want the fix path", res.Report)
	}
	if ft.count("celebrate") != 0 {
		t.Fatal("the ship path should not have executed")
	}
}

// Given a bounded draft→critique loop, When critique withholds approval
// twice and approves on the third round, Then the body re-runs three
// times and the report carries the final round.
func TestRunBoundedLoop(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["draft"] = "draft text"
	var approvals atomic.Int32
	critique := func(_ context.Context, _ TaskRequest) (TaskResult, error) {
		if approvals.Add(1) < 3 {
			return TaskResult{Value: map[string]any{"approved": false, "note": "again"}}, nil
		}
		return TaskResult{Value: map[string]any{"approved": true, "note": "done"}}, nil
	}
	g := Graph{
		Name: "loop",
		Nodes: []Node{
			{ID: "draft", Type: NodeTask, Agent: &AgentSpec{Name: "writer", Persona: "you draft"}, Prompt: "draft"},
			{ID: "critique", Type: NodeTask, Agent: &AgentSpec{Name: "critic"}, Prompt: "critique",
				Schema: &Schema{Fields: map[string]Field{"approved": {Type: "boolean"}, "note": {Type: "string"}}}},
			{ID: "out", Type: NodeReport, Text: "{{critique.note}}"},
		},
		Edges: []Edge{
			{From: "draft", To: "critique"},
			{From: "critique", To: "draft", Type: EdgeCond, When: &Predicate{Path: "approved", Op: "eq", Value: false}, MaxRounds: 5},
			{From: "critique", To: "out"},
		},
	}
	res, err := Run(context.Background(), g, Options{Task: func(ctx context.Context, req TaskRequest) (TaskResult, error) {
		if req.Prompt == "critique" {
			return critique(ctx, req)
		}
		return ft.exec(ctx, req)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report != "done" {
		t.Fatalf("report = %q", res.Report)
	}
	if got := ft.count("draft"); got != 3 {
		t.Fatalf("draft ran %d times, want 3", got)
	}
}

// Given a fan-out of four with MaxAgents two, When Run executes it, Then
// exactly two tasks are in flight at the peak and all four complete.
func TestRunMaxAgentsConcurrency(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["list"] = map[string]any{"items": []any{"1", "2", "3", "4"}}
	for _, i := range []string{"1", "2", "3", "4"} {
		ft.answers["do "+i] = i
	}
	var inFlight, maxInFlight atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	g := Graph{
		Name: "conc",
		Nodes: []Node{
			{ID: "seed", Type: NodeTask, Agent: &AgentSpec{Name: "seeder"}, Prompt: "list",
				Schema: &Schema{Fields: map[string]Field{"items": {Type: "array"}}}},
			{ID: "work", Type: NodeTask, Agent: &AgentSpec{Name: "w-{{item}}"}, Prompt: "do {{item}}"},
			{ID: "out", Type: NodeReport, Text: "{{work}}"},
		},
		Edges: []Edge{
			{From: "seed", To: "work", Type: EdgeFan, Over: "items"},
			{From: "work", To: "out"},
		},
	}
	done := make(chan RunResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := Run(context.Background(), g, Options{MaxAgents: 2, Task: func(ctx context.Context, req TaskRequest) (TaskResult, error) {
			if req.Prompt == "list" {
				return ft.exec(ctx, req) // the seed bypasses the barrier
			}
			cur := inFlight.Add(1)
			for {
				peak := maxInFlight.Load()
				if cur <= peak || maxInFlight.CompareAndSwap(peak, cur) {
					break
				}
			}
			started <- struct{}{}
			select {
			case <-release:
			case <-time.After(4 * time.Second):
				// A serialized runtime never reaches the pair barrier.
			}
			inFlight.Add(-1)
			return ft.exec(ctx, req)
		}})
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("two tasks never started together; concurrency capped below MaxAgents")
		}
	}
	close(release)
	select {
	case res := <-done:
		if agg, ok := res.Nodes["work"].([]any); !ok || len(agg) != 4 {
			t.Fatalf("aggregate = %#v", res.Nodes["work"])
		}
	case err := <-errCh:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("run did not settle")
	}
	if peak := maxInFlight.Load(); peak != 2 {
		t.Fatalf("peak in-flight = %d, want 2", peak)
	}
}

// Given QueueDepth two and a four-item fan-out, When Run executes it,
// Then the run fails with ErrQueueDepth rather than trimming the work.
func TestRunQueueDepthRejects(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["list"] = map[string]any{"items": []any{"1", "2", "3", "4"}}
	g := Graph{
		Name: "deep",
		Nodes: []Node{
			{ID: "seed", Type: NodeTask, Agent: &AgentSpec{Name: "s"}, Prompt: "list",
				Schema: &Schema{Fields: map[string]Field{"items": {Type: "array"}}}},
			{ID: "work", Type: NodeTask, Agent: &AgentSpec{Name: "w"}, Prompt: "do"},
		},
		Edges: []Edge{{From: "seed", To: "work", Type: EdgeFan, Over: "items"}},
	}
	_, err := Run(context.Background(), g, Options{MaxAgents: 1, QueueDepth: 2, Task: ft.exec})
	if err == nil || !strings.Contains(err.Error(), "queue-depth") {
		t.Fatalf("err = %v, want ErrQueueDepth", err)
	}
}

// Given a run that failed after one settled task, When the same graph
// runs again with the same journal, Then the settled task replays without
// executing and only the remaining work runs live.
func TestRunJournalResume(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["first"] = "one"
	j := NewMemJournal()
	g := Graph{
		Name: "resume",
		Nodes: []Node{
			{ID: "a", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "first"},
			{ID: "b", Type: NodeTask, Agent: &AgentSpec{Name: "x"}, Prompt: "second"},
			{ID: "out", Type: NodeReport, Text: "{{a}} {{b}}"},
		},
		Edges: []Edge{{From: "a", To: "b"}, {From: "b", To: "out"}},
	}
	failSecond := func(ctx context.Context, req TaskRequest) (TaskResult, error) {
		if req.Prompt == "second" {
			return TaskResult{}, fmt.Errorf("provider hiccup")
		}
		return ft.exec(ctx, req)
	}
	if _, err := Run(context.Background(), g, Options{Task: failSecond, Journal: j}); err == nil {
		t.Fatal("first run should fail at the second task")
	}
	ft.answers["second"] = "two"
	res, err := Run(context.Background(), g, Options{
		Task: func(ctx context.Context, req TaskRequest) (TaskResult, error) {
			if req.Prompt == "first" {
				return TaskResult{}, fmt.Errorf("settled task re-executed instead of replaying")
			}
			return ft.exec(ctx, req)
		},
		Journal: j,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report != "one two" {
		t.Fatalf("report = %q", res.Report)
	}
}

// Given a schema with an enum, When a task answers outside it, Then the
// run fails naming the field — an invalid answer never flows downstream.
func TestRunSchemaRejects(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["judge"] = map[string]any{"verdict": "maybe"}
	g := Graph{
		Name: "typed",
		Nodes: []Node{
			{ID: "j", Type: NodeTask, Agent: &AgentSpec{Name: "judge"}, Prompt: "judge",
				Schema: &Schema{Fields: map[string]Field{"verdict": {Type: "enum", Enum: []string{"pass", "fail"}}}}},
			{ID: "out", Type: NodeReport, Text: "{{j.verdict}}"},
		},
		Edges: []Edge{{From: "j", To: "out"}},
	}
	_, err := Run(context.Background(), g, Options{Task: ft.exec})
	if err == nil || !strings.Contains(err.Error(), `field "verdict"`) {
		t.Fatalf("err = %v, want the schema violation", err)
	}
}

// Given a fan edge whose over path is not a list, When the fan fires,
// Then the run fails naming the edge rather than fanning zero items.
func TestRunFanOverNonList(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["seed"] = map[string]any{"notalist": 3}
	g := Graph{
		Name: "badfan",
		Nodes: []Node{
			{ID: "seed", Type: NodeTask, Agent: &AgentSpec{Name: "s"}, Prompt: "seed",
				Schema: &Schema{Fields: map[string]Field{"notalist": {Type: "number"}}}},
			{ID: "work", Type: NodeTask, Agent: &AgentSpec{Name: "w"}, Prompt: "do"},
		},
		Edges: []Edge{{From: "seed", To: "work", Type: EdgeFan, Over: "notalist"}},
	}
	_, err := Run(context.Background(), g, Options{Task: ft.exec})
	if err == nil || !strings.Contains(err.Error(), "is not a list") {
		t.Fatalf("err = %v, want the non-list fan failure", err)
	}
}

// Given predicates over a decoded result, When Eval runs each, Then the
// ops answer per their JSON semantics.
func TestPredicateEval(t *testing.T) {
	res := map[string]any{
		"approved": true,
		"count":    float64(3),
		"tags":     []any{"a", "b"},
		"nested":   map[string]any{"severity": "high"},
		"empty":    "",
	}
	cases := []struct {
		p    Predicate
		want bool
	}{
		{Predicate{Path: "approved", Op: "eq", Value: true}, true},
		{Predicate{Path: "count", Op: "gte", Value: 3}, true},
		{Predicate{Path: "count", Op: "gte", Value: 4}, false},
		{Predicate{Path: "nested.severity", Op: "in", Value: []any{"high", "critical"}}, true},
		{Predicate{Path: "missing", Op: "exists"}, false},
		{Predicate{Path: "nested.severity", Op: "exists"}, true},
		{Predicate{Path: "tags", Op: "empty"}, false},
		{Predicate{Path: "empty", Op: "empty"}, true},
		{Predicate{Path: "missing", Op: "eq", Value: "x"}, false},
	}
	for _, tc := range cases {
		if got := Eval(tc.p, res); got != tc.want {
			t.Errorf("Eval(%+v) = %v, want %v", tc.p, got, tc.want)
		}
	}
}

// Given command journaling, When the same graph runs twice with one
// journal, Then the command executes once and replays the second time.
func TestRunCommandJournalReplay(t *testing.T) {
	ft := newFakeTasks()
	ft.answers["seed"] = "go"
	j := NewMemJournal()
	g := Graph{
		Name: "cmdreplay",
		Nodes: []Node{
			{ID: "seed", Type: NodeTask, Agent: &AgentSpec{Name: "s"}, Prompt: "seed"},
			{ID: "cmd", Type: NodeCommand, Command: &CommandSpec{Cmd: "make", Args: []string{"build"}}},
			{ID: "out", Type: NodeReport, Text: "{{cmd.exitCode}}"},
		},
		Edges: []Edge{{From: "seed", To: "cmd"}, {From: "cmd", To: "out"}},
	}
	calls := 0
	cmd := func(_ context.Context, _ CommandRequest) (CommandResult, error) {
		calls++
		return CommandResult{ExitCode: 0}, nil
	}
	if _, err := Run(context.Background(), g, Options{Task: ft.exec, Command: cmd, Journal: j}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), g, Options{Task: ft.exec, Journal: j}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("command ran %d times, want 1 (second run replays)", calls)
	}
}
