package a2a

import (
	"context"
	"errors"
	"iter"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// --- executors for boundary scenarios ---

// hangExecutor answers input-required on the first message for a context
// and completes on the second — the protocol's only suspension loop.
type hangExecutor struct {
	mu    sync.Mutex
	asked map[string]bool
}

func newHangExecutor() *hangExecutor { return &hangExecutor{asked: map[string]bool{}} }

func (h *hangExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		h.mu.Lock()
		first := !h.asked[req.ContextID]
		h.asked[req.ContextID] = true
		h.mu.Unlock()
		cid := req.ContextID
		if cid == "" {
			cid = "hang-ctx"
		}
		task := enginea2a.Task{ID: "hang|" + cid, ContextID: cid}
		if first {
			task.State = enginea2a.TaskInputRequired
			task.StatusMessage = "need approval"
			yield(enginea2a.TaskEvent{Task: task}, nil)
			return
		}
		task.State = enginea2a.TaskCompleted
		task.StatusMessage = "approved and done: " + req.Message
		yield(enginea2a.TaskEvent{Task: task}, nil)
	}
}

func (h *hangExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// failExecutor fails every delegation.
type failExecutor struct{}

func (failExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		cid := req.ContextID
		if cid == "" {
			cid = "f"
		}
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{ID: "f|" + cid, ContextID: cid, State: enginea2a.TaskFailed, StatusMessage: "boom"}}, nil)
	}
}

func (failExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// refuseExecutor errors before any event — the refusal shape (no task).
type refuseExecutor struct{}

func (refuseExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{}, errors.New("a2a: refused: quota exceeded"))
	}
}

func (refuseExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// partsExecutor echoes the flattened text of the wire message — proving
// multi-part text joins and non-text parts drop.
type partsExecutor struct {
	last enginea2a.TaskRequest
	mu   sync.Mutex
}

func (p *partsExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	p.mu.Lock()
	p.last = *req
	p.mu.Unlock()
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID: "p", ContextID: req.ContextID, State: enginea2a.TaskCompleted,
			StatusMessage: "got: " + req.Message,
		}}, nil)
	}
}

func (p *partsExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// --- boundary tests ---

// TestAgentCardRoute pins the discovery surface: the well-known path
// serves the card with the advertised name, skills and streaming flag.
func TestAgentCardRoute(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{
		Name:      "boundary",
		Streaming: true,
		Skills:    []enginea2a.Skill{{ID: "s1", Name: "Skill One", Tags: []string{"x"}}},
	}, echoExecutor{})

	resp, err := http.Get(base + "/.well-known/agent-card.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("card status = %d", resp.StatusCode)
	}
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	card := string(body[:n])
	for _, want := range []string{`"boundary"`, "Skill One", `"streaming":true`, "JSONRPC"} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q in %s", want, card)
		}
	}
}

// TestEmptyNameRejected: no card, no server.
func TestEmptyNameRejected(t *testing.T) {
	if _, err := NewJSONRPCServer(enginea2a.AgentCard{}, echoExecutor{}); err == nil {
		t.Fatal("empty card name accepted")
	}
}

// TestInputRequiredLoop: the first send suspends (input-required, NOT
// terminal); the second send on the same context completes. The wire
// carries both states faithfully.
func TestInputRequiredLoop(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "hang", Streaming: true}, newHangExecutor())
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "hang", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	task, err := remote.Send(context.Background(), "", "first", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != enginea2a.TaskInputRequired {
		t.Fatalf("first send state = %s", task.State)
	}
	if task.State.Terminal() {
		t.Fatal("input-required must not be terminal")
	}
	if task.ContextID == "" {
		t.Fatal("context id not surfaced on suspension")
	}

	// The answer rides the same context: the executor sees the follow-up
	// and completes.
	task2, err := remote.Send(context.Background(), task.ContextID, "second", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if task2.State != enginea2a.TaskCompleted || !strings.Contains(task2.StatusMessage, "second") {
		t.Fatalf("second send = %+v err = %v", task2, err)
	}
	if task2.ContextID != task.ContextID {
		t.Fatalf("context drifted: %q vs %q", task2.ContextID, task.ContextID)
	}
}

// TestFailedStateTranslation: a failing executor surfaces TASK_STATE_FAILED
// with its message.
func TestFailedStateTranslation(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "fail"}, failExecutor{})
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "fail", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	task, err := remote.Send(context.Background(), "", "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if task.State != enginea2a.TaskFailed || task.StatusMessage != "boom" {
		t.Fatalf("task = %+v", task)
	}
}

// TestRefusalBeforeTask: an executor error before the first event maps to
// a transport-level error, not a phantom task.
func TestRefusalBeforeTask(t *testing.T) {
	base := serveCard(t, enginea2a.AgentCard{Name: "refuse"}, refuseExecutor{})
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "refuse", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	if _, err := remote.Send(context.Background(), "", "x", ""); err == nil {
		t.Fatal("refusal did not surface as an error")
	}
}

// TestMultipartTextJoins: several text parts join with newlines; a data
// part drops without breaking the request.
func TestMultipartTextJoins(t *testing.T) {
	exec := &partsExecutor{}
	base := serveCard(t, enginea2a.AgentCard{Name: "parts"}, exec)
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "parts", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	// Send a raw multi-part message through the SDK client.
	msg := sdk.NewMessage(sdk.MessageRoleUser,
		sdk.NewTextPart("line one"),
		sdk.NewDataPart(map[string]any{"ignored": true}),
		sdk.NewTextPart("line two"),
	)
	res, err := remote.client.SendMessage(context.Background(), &sdk.SendMessageRequest{Message: msg})
	if err != nil {
		t.Fatal(err)
	}
	task, ok := res.(*sdk.Task)
	if !ok {
		t.Fatalf("result type = %T", res)
	}
	got := ""
	if task.Status.Message != nil {
		for _, p := range task.Status.Message.Parts {
			if txt, ok := p.Content.(sdk.Text); ok {
				got += string(txt)
			}
		}
	}
	if got != "got: line one\nline two" {
		t.Fatalf("joined text = %q", got)
	}
}

// TestDialUnreachable: a dead endpoint surfaces a dial error, and an
// Optional remote reports itself as optional.
func TestDialUnreachable(t *testing.T) {
	// Bind then close: a port that refuses connections.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadURL := "http://" + ln.Addr().String()
	ln.Close()

	if _, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "dead", CardURL: deadURL}); err == nil {
		t.Fatal("unreachable endpoint accepted")
	} else if !strings.Contains(err.Error(), "dead") {
		t.Fatalf("error does not name the remote: %v", err)
	}

	if _, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "dead-optional", CardURL: deadURL, Optional: true}); err == nil || !strings.Contains(err.Error(), "optional") {
		t.Fatalf("optional remote error = %v", err)
	}
}

// TestDialBadCard: a live endpoint serving something other than a card
// (404, or non-JSON) is a dial failure.
func TestDialBadCard(t *testing.T) {
	srv := &http.Server{Handler: http.NotFoundHandler()}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	if _, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "bad", CardURL: "http://" + ln.Addr().String()}); err == nil {
		t.Fatal("404 card accepted")
	}
}

// TestConnectTimeoutBounds: ConnectTimeout bounds the card fetch.
func TestConnectTimeoutBounds(t *testing.T) {
	// A listener that accepts and never answers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// hold the connection open, serve nothing
			_ = conn
		}
	}()

	start := time.Now()
	_, err = Dial(context.Background(), enginea2a.A2ARemoteSpec{
		Name: "slow", CardURL: "http://" + ln.Addr().String(), ConnectTimeout: 300 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("silent endpoint accepted")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout not honored: %v", time.Since(start))
	}
}

// TestCallerMetadataArrives: the caller attribution and workspace selector
// survive the wire into the TaskRequest.
func TestCallerMetadataArrives(t *testing.T) {
	exec := &partsExecutor{}
	base := serveCard(t, enginea2a.AgentCard{Name: "meta"}, exec)
	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "meta", CardURL: base})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	if _, err := remote.Send(context.Background(), "ctx-9", "hello", "workspace:app"); err != nil {
		t.Fatal(err)
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	if exec.last.Caller != "workspace:app" || exec.last.ContextID != "ctx-9" || exec.last.Message != "hello" {
		t.Fatalf("request drifted: %+v", exec.last)
	}
}
