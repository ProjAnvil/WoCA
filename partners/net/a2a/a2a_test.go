package a2a

import (
	"context"
	"iter"
	"net"
	"net/http"
	"strings"
	"testing"

	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// echoExecutor is a minimal Executor for round-trip tests: one working
// snapshot, one delta, one completed snapshot with the message echoed.
type echoExecutor struct{}

func (echoExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		cid := req.ContextID
		if cid == "" {
			cid = "minted"
		}
		if !yield(enginea2a.TaskEvent{Task: enginea2a.Task{ID: "t1", ContextID: cid, State: enginea2a.TaskWorking}}, nil) {
			return
		}
		if !yield(enginea2a.TaskEvent{Delta: "echo: "}, nil) {
			return
		}
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{ID: "t1", ContextID: cid, State: enginea2a.TaskCompleted, StatusMessage: "echo: " + req.Message}}, nil)
	}
}

func (echoExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{ID: taskID, State: enginea2a.TaskCanceled}}, nil)
	}
}

// serveCard starts an HTTP server for a NewJSONRPCServer handler on a
// pre-created listener, so the card can advertise the real URL.
func serveCard(t *testing.T, card enginea2a.AgentCard, exec enginea2a.Executor) (base string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	card.URL = "http://" + ln.Addr().String()
	handler, err := NewJSONRPCServer(card, exec)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return card.URL
}

// TestServerRoundTrip serves an executor behind NewJSONRPCServer and dials
// it with the SDK client via the loopback surface — proving the wire face,
// the card route, and the vocabulary translation end to end.
func TestServerRoundTrip(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{
		Name:      "echo",
		Streaming: true,
		Skills:    []enginea2a.Skill{{ID: "echo", Name: "Echo"}},
	}, echoExecutor{})

	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "echo", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	if got := remote.Card().Name; got != "echo" {
		t.Fatalf("card name = %q", got)
	}
	task, err := remote.Send(context.Background(), "", "hello", "caller-1")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != enginea2a.TaskCompleted {
		t.Fatalf("state = %s msg = %q", task.State, task.StatusMessage)
	}
	if !strings.Contains(task.StatusMessage, "hello") {
		t.Fatalf("echo missing: %q", task.StatusMessage)
	}
	if task.ContextID == "" {
		t.Fatal("context id not surfaced")
	}
}

// TestServerStreamRoundTrip exercises the streaming path: deltas arrive as
// events before the terminal snapshot.
func TestServerStreamRoundTrip(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "echo", Streaming: true}, echoExecutor{})

	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "echo", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	var delta strings.Builder
	terminal := enginea2a.TaskState("")
	for ev, err := range remote.Stream(context.Background(), "", "hi", "") {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Delta != "" {
			delta.WriteString(ev.Delta)
		}
		if ev.Task.State.Terminal() {
			terminal = ev.Task.State
		}
	}
	if delta.String() == "" {
		t.Fatal("no delta events received")
	}
	if terminal != enginea2a.TaskCompleted {
		t.Fatalf("terminal = %s", terminal)
	}
}
