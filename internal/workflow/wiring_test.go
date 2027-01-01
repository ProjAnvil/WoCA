package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"

	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/wocadb"
)

// Given a scripted invoker, When AgentTasks runs a prose task and a typed
// task, Then the thread derives from run+agent, the persona heads the
// conversation, and the typed answer decodes from fenced JSON.
func TestAgentTasksThreadsAndAnswers(t *testing.T) {
	var mu sync.Mutex
	threads := map[string]int{}
	personas := map[string]bool{}
	answers := map[string]string{
		"plain": "just prose",
		"typed\n```json\n{\"verdict\":\"pass\"}\n```\n": "",
	}
	_ = answers
	inv := Invoker(func(ctx context.Context, hist []messages.Message, threadID string) ([]messages.Message, error) {
		mu.Lock()
		threads[threadID]++
		if hist[0].Role == messages.RoleSystem {
			personas[hist[0].Content] = true
		}
		mu.Unlock()
		prompt := hist[len(hist)-1].Content
		switch prompt {
		case "plain":
			return []messages.Message{messages.AI("just prose")}, nil
		case "typed":
			return []messages.Message{messages.AI("```json\n{\"verdict\":\"pass\"}\n```")}, nil
		}
		return nil, fmt.Errorf("unexpected prompt %q", prompt)
	})
	tasks := AgentTasks{Invoke: inv, RunID: "run-9", CallID: "call-9"}

	res, err := tasks.Task(context.Background(), TaskRequest{Agent: "judge", Prompt: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Value != "just prose" {
		t.Fatalf("prose answer = %#v", res.Value)
	}

	schema := &Schema{Fields: map[string]Field{"verdict": {Type: "enum", Enum: []string{"pass", "fail"}}}}
	res, err = tasks.Task(context.Background(), TaskRequest{Agent: "judge", Persona: "You judge.", Prompt: "typed", Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := res.Value.(map[string]any)
	if !ok || m["verdict"] != "pass" {
		t.Fatalf("typed answer = %#v", res.Value)
	}

	mu.Lock()
	defer mu.Unlock()
	if threads["wf-run-9-judge"] != 2 {
		t.Fatalf("threads = %v, want both tasks on one thread", threads)
	}
	if !personas["You judge."] {
		t.Fatal("persona never headed the conversation")
	}
}

// Given a typed task whose answer is not JSON, When AgentTasks runs it,
// Then the task fails naming the answer shape.
func TestAgentTasksRejectsNonObjectAnswer(t *testing.T) {
	inv := Invoker(func(_ context.Context, _ []messages.Message, _ string) ([]messages.Message, error) {
		return []messages.Message{messages.AI("no json here")}, nil
	})
	tasks := AgentTasks{Invoke: inv, RunID: "r"}
	schema := &Schema{Fields: map[string]Field{"verdict": {Type: "string"}}}
	if _, err := tasks.Task(context.Background(), TaskRequest{Agent: "j", Prompt: "p", Schema: schema}); err == nil {
		t.Fatal("non-object answer should fail the task")
	}
}

// Given a ModelGate of one slot, When two model calls race, Then they
// serialize (the second admits only after the first releases) and a
// cancelled ctx aborts its wait.
func TestModelGateCapsAndCancels(t *testing.T) {
	gate := NewModelGate(1)
	if NewModelGate(0) != nil {
		t.Fatal("limit 0 must yield no gate")
	}
	req := middleware.ModelRequest{}
	handler := func(ctx context.Context, r middleware.ModelRequest) (middleware.ModelResponse, error) {
		return middleware.ModelResponse{}, nil
	}

	inFirst := make(chan struct{})
	release := make(chan struct{})
	var served atomic.Int32
	first := func() {
		_, _ = gate.WrapModelCall(context.Background(), req, func(ctx context.Context, r middleware.ModelRequest) (middleware.ModelResponse, error) {
			served.Add(1)
			close(inFirst)
			<-release
			return middleware.ModelResponse{}, nil
		})
	}
	go first()
	<-inFirst

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = gate.WrapModelCall(context.Background(), req, func(ctx context.Context, r middleware.ModelRequest) (middleware.ModelResponse, error) {
			served.Add(1)
			return middleware.ModelResponse{}, nil
		})
	}()
	select {
	case <-done:
		t.Fatal("second call admitted while the first held the slot")
	case <-time.After(50 * time.Millisecond):
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gate.WrapModelCall(cancelCtx, req, handler); err == nil {
		t.Fatal("cancelled ctx should abort the wait")
	}
	close(release)
	<-done
	if served.Load() != 2 {
		t.Fatalf("served = %d, want both calls through", served.Load())
	}
}

// Given a wocadb handle with the workflow_journal table, When tasks and
// commands record and look up, Then values round-trip and unknown keys
// miss.
func TestDBJournalRoundTrip(t *testing.T) {
	db, err := wocadb.Open(filepath.Join(t.TempDir(), "wf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	j := NewDBJournal(db)

	if _, ok := j.LookupTask(context.Background(), "missing"); ok {
		t.Fatal("unknown key must miss")
	}
	if err := j.RecordTask(context.Background(), "k1", TaskResult{Value: map[string]any{"approved": true}}); err != nil {
		t.Fatal(err)
	}
	got, ok := j.LookupTask(context.Background(), "k1")
	if !ok {
		t.Fatal("recorded task missing")
	}
	raw, _ := json.Marshal(got.Value)
	if string(raw) != `{"approved":true}` {
		t.Fatalf("task value = %s", raw)
	}
	if err := j.RecordCommand(context.Background(), "c1", CommandResult{ExitCode: 2, Stderr: "boom"}); err != nil {
		t.Fatal(err)
	}
	cmd, ok := j.LookupCommand(context.Background(), "c1")
	if !ok || cmd.ExitCode != 2 || cmd.Stderr != "boom" {
		t.Fatalf("command value = %+v ok=%v", cmd, ok)
	}
}

// Given bound handles with a fake invoker, When the WorkflowRun tool
// invokes with a graph, Then the run settles and the report returns as
// the tool content.
func TestRunToolEndToEnd(t *testing.T) {
	inv := Invoker(func(_ context.Context, _ []messages.Message, _ string) ([]messages.Message, error) {
		return []messages.Message{messages.AI(`{"files":["a","b"]}`)}, nil
	})
	h := NewHandles()
	h.Bind(inv, nil, settings.None{}, nil, t.TempDir())

	tool := RunTool(h)
	graph := `{
	  "name": "tiny",
	  "nodes": [
	    {"id":"s","type":"task","agent":{"name":"surveyor"},"prompt":"list",
	     "schema":{"fields":{"files":{"type":"array"}}}},
	    {"id":"r","type":"task","agent":{"name":"rev-{{item}}"},"prompt":"rev {{item}}"},
	    {"id":"out","type":"report","text":"count {{r}}"}
	  ],
	  "edges": [
	    {"from":"s","to":"r","type":"fan","over":"files"},
	    {"from":"r","to":"out"}
	  ]
	}`
	// The fan instances return prose (no schema), aggregated in order.
	res, err := tool.Invoke(context.Background(), map[string]any{"graph": graph})
	if err != nil {
		t.Fatal(err)
	}
	if res.Content == "" || res.Content == "Error: " {
		t.Fatalf("tool content = %q", res.Content)
	}
	if !strings.Contains(res.Content, "count [") {
		t.Fatalf("report missing aggregate: %q", res.Content)
	}
}
