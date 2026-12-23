package a2a

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	coremessages "github.com/projanvil/langchain-golang/core/messages"

	engine "github.com/projanvil/woca/engine"
	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// --- executors for concurrency scenarios ---

// slowExecutor sleeps before completing — the cancellation probe.
type slowExecutor struct {
	delay time.Duration
}

func (s slowExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.delay):
		}
		cid := req.ContextID
		if cid == "" {
			cid = "slow"
		}
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID: "slow|" + cid, ContextID: cid, State: enginea2a.TaskCompleted,
			StatusMessage: "finally: " + req.Message,
		}}, nil)
	}
}

func (s slowExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// namedExecutor answers with a per-workspace reply — the fan-out target.
type namedExecutor struct {
	name string
}

func (n namedExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID: n.name, ContextID: req.ContextID, State: enginea2a.TaskCompleted,
			StatusMessage: n.name + " finished: " + req.Message,
		}}, nil)
	}
}

func (n namedExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// TestConcurrentSends hammers one locally-listening JSON-RPC server from
// many goroutines: every caller must see its own echo, none of the others.
func TestConcurrentSends(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "echo", Streaming: true}, echoExecutor{})

	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "echo", CardURL: base})
			if err != nil {
				errs <- fmt.Errorf("goroutine %d dial: %w", i, err)
				return
			}
			defer remote.Close()
			msg := fmt.Sprintf("payload-%02d", i)
			task, err := remote.Send(context.Background(), "", msg, "")
			if err != nil {
				errs <- fmt.Errorf("goroutine %d send: %w", i, err)
				return
			}
			if task.State != enginea2a.TaskCompleted || !strings.Contains(task.StatusMessage, msg) {
				errs <- fmt.Errorf("goroutine %d got %q (state %s) — crosstalk", i, task.StatusMessage, task.State)
				return
			}
			errs <- nil
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestConcurrentStreams runs several streaming delegations against one
// server at once; each stream must deliver its own delta and terminal.
func TestConcurrentStreams(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "echo", Streaming: true}, echoExecutor{})

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "echo", CardURL: base})
			if err != nil {
				errs <- err
				return
			}
			defer remote.Close()
			msg := fmt.Sprintf("stream-%02d", i)
			var delta strings.Builder
			terminal := enginea2a.TaskState("")
			for ev, err := range remote.Stream(context.Background(), "", msg, "") {
				if err != nil {
					errs <- err
					return
				}
				delta.WriteString(ev.Delta)
				if ev.Task.State.Terminal() {
					terminal = ev.Task.State
					if !strings.Contains(ev.Task.StatusMessage, msg) {
						errs <- fmt.Errorf("stream %d terminal message crosstalk: %q", i, ev.Task.StatusMessage)
						return
					}
				}
			}
			if delta.String() == "" || terminal != enginea2a.TaskCompleted {
				errs <- fmt.Errorf("stream %d: delta=%q terminal=%s", i, delta.String(), terminal)
				return
			}
			errs <- nil
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestMultipleClientsOneServer: three RemoteAgent handles on one locally
// listening server interleave requests without interference.
func TestMultipleClientsOneServer(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "echo", Streaming: true}, echoExecutor{})
	remotes := make([]*RemoteAgent, 3)
	for i := range remotes {
		remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "echo", CardURL: base})
		if err != nil {
			t.Fatal(err)
		}
		defer remote.Close()
		remotes[i] = remote
	}
	var wg sync.WaitGroup
	for i, remote := range remotes {
		wg.Add(1)
		go func(i int, remote *RemoteAgent) {
			defer wg.Done()
			for round := 0; round < 5; round++ {
				msg := fmt.Sprintf("c%d-r%d", i, round)
				task, err := remote.Send(context.Background(), "", msg, "")
				if err != nil || task.State != enginea2a.TaskCompleted || !strings.Contains(task.StatusMessage, msg) {
					t.Errorf("client %d round %d: %v %+v", i, round, err, task)
					return
				}
			}
		}(i, remote)
	}
	wg.Wait()
}

// TestClientContextCancel: cancelling the caller's context aborts a slow
// delegation with an error (not a hang), and the server keeps serving
// afterwards.
func TestClientContextCancel(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "slow"}, slowExecutor{delay: 5 * time.Second})
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "slow", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := remote.Send(ctx, "", "too slow", ""); err == nil {
		t.Fatal("cancelled context did not surface as an error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("send did not abort with the context: %v", time.Since(start))
	}

	// The server is unharmed: a fresh (patient) call completes.
	task, err := remote.Send(context.Background(), "", "patient", "")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != enginea2a.TaskCompleted || !strings.Contains(task.StatusMessage, "patient") {
		t.Fatalf("post-cancel task = %+v", task)
	}
}

// TestThreeWorkspacesFanOut is the single-machine, many-goroutines shape:
// one real caller agent whose single model response carries THREE delegate
// tool calls; the harness runs them concurrently against three locally
// listening JSON-RPC servers, and every reply lands in the transcript.
func TestThreeWorkspacesFanOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	names := []string{"ws-alpha", "ws-beta", "ws-gamma"}
	cards := make([]enginea2a.AgentCard, 0, len(names))
	type endpoint struct {
		name string
		base string
	}
	endpoints := make([]endpoint, 0, len(names))
	for _, name := range names {
		exec := namedExecutor{name: name}
		base := serveCard(t, enginea2a.AgentCard{Name: name, Streaming: true}, exec)
		endpoints = append(endpoints, endpoint{name: name, base: base})
		cards = append(cards, enginea2a.AgentCard{Name: name, Skills: []enginea2a.Skill{{ID: "work", Name: "Work"}}})
	}

	// The capability holds one routing executor: the delegate tool's
	// workspace selector arrives as metadata and routes to the dialed peer.
	cap0 := &enginea2a.Capability{}
	route := &routingExecutor{routes: map[string]enginea2a.Executor{}}
	for _, ep := range endpoints {
		remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: ep.name, CardURL: ep.base})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = remote.Close() })
		route.routes[ep.name] = &remoteExecutor{agent: remote}
	}
	cap0.Store(route, cards)

	script := language.NewFakeChatModel(language.WithResponses(
		coremessages.Message{
			Role: coremessages.RoleAI,
			ToolCalls: []coremessages.ToolCall{
				{ID: "fan-1", Name: "delegate", Args: map[string]any{"workspace": "ws-alpha", "message": "job a"}},
				{ID: "fan-2", Name: "delegate", Args: map[string]any{"workspace": "ws-beta", "message": "job b"}},
				{ID: "fan-3", Name: "delegate", Args: map[string]any{"workspace": "ws-gamma", "message": "job c"}},
			},
		},
		coremessages.Message{Role: coremessages.RoleAI, Content: "A final: all three done."},
	))

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := engine.Query(ctx, "fan the work out to all three workspaces",
		engine.WithWorkdir(t.TempDir()),
		engine.WithChatModel(script),
		engine.WithAgent2Agent(cap0),
		engine.WithPermissionMode("bypassPermissions"),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var res *engine.Result
	for ev := range s.Events() {
		if ev.Type == engine.EventResult {
			res = ev.Result
		}
	}
	if res == nil || res.IsError {
		t.Fatalf("result = %+v", res)
	}
	tr := s.Transcript()
	for _, name := range names {
		if !transcriptHas(tr, name+" finished: job") {
			t.Errorf("reply from %s missing from transcript (%d messages)", name, len(tr))
		}
	}
}

// routingExecutor forwards each delegation to the dialed peer selected by
// the workspace metadata.
type routingExecutor struct {
	routes map[string]enginea2a.Executor
}

func (r *routingExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	target, ok := r.routes[req.Metadata["workspace"]]
	if !ok {
		return func(yield func(enginea2a.TaskEvent, error) bool) {
			yield(enginea2a.TaskEvent{}, fmt.Errorf("a2a: no route for %q", req.Metadata["workspace"]))
		}
	}
	return target.Handle(ctx, req)
}

func (r *routingExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}
