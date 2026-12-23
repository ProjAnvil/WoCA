package a2a

import (
	"context"
	"fmt"
	"iter"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	coremessages "github.com/projanvil/langchain-golang/core/messages"

	engine "github.com/projanvil/woca/engine"
	enginea2a "github.com/projanvil/woca/engine/a2a"
)

// Two-agent end-to-end: a real caller agent (engine harness, scripted
// model) delegates through its WithAgent2Agent toolset to a real target
// agent, over both executor flavors — in-process (direct Query) and wire
// (JSON-RPC over HTTP). This is the capability test for the whole chain:
// Toolset → Capability → Executor → target engine turn → reply.

// targetExecutor adapts a target engine onto the Executor seam: one
// delegation is one Query turn; the reply text completes the task. It
// records the prompts it received for assertions.
type targetExecutor struct {
	target   func(ctx context.Context, message string) (string, error)
	received atomic.Value // []string
}

func (t *targetExecutor) record(msg string) {
	cur, _ := t.received.Load().([]string)
	t.received.Store(append(cur, msg))
}

func (t *targetExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		cid := req.ContextID
		if cid == "" {
			cid = "e2e-ctx"
		}
		t.record(req.Message)
		reply, err := t.target(ctx, req.Message)
		if err != nil {
			yield(enginea2a.TaskEvent{}, fmt.Errorf("target: %w", err))
			return
		}
		yield(enginea2a.TaskEvent{Task: enginea2a.Task{
			ID:            "e2e|" + cid,
			ContextID:     cid,
			State:         enginea2a.TaskCompleted,
			StatusMessage: reply,
			Caller:        req.Caller,
		}}, nil)
	}
}

func (t *targetExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// remoteExecutor wraps a dialed RemoteAgent into the Executor seam — the
// caller side of the wire flavor.
type remoteExecutor struct {
	agent *RemoteAgent
}

func (r *remoteExecutor) Handle(ctx context.Context, req *enginea2a.TaskRequest) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {
		task, err := r.agent.Send(ctx, req.ContextID, req.Message, req.Caller)
		if err != nil {
			yield(enginea2a.TaskEvent{}, err)
			return
		}
		yield(enginea2a.TaskEvent{Task: task}, nil)
	}
}

func (r *remoteExecutor) Cancel(ctx context.Context, taskID string) iter.Seq2[enginea2a.TaskEvent, error] {
	return func(yield func(enginea2a.TaskEvent, error) bool) {}
}

// callerScript is the caller agent's model script: first response issues
// the delegate tool call, second response concludes the turn.
func callerScript() *language.FakeChatModel {
	return language.NewFakeChatModel(language.WithResponses(
		coremessages.Message{
			Role: coremessages.RoleAI,
			ToolCalls: []coremessages.ToolCall{{
				ID:   "e2e-call-1",
				Name: "delegate",
				Args: map[string]any{"workspace": "workspace-b", "message": "run the audit"},
			}},
		},
		coremessages.Message{Role: coremessages.RoleAI, Content: "A final: delegation done."},
	))
}

func targetModel() *language.FakeChatModel {
	return language.NewFakeChatModel(language.WithResponses(
		coremessages.AI("B done: audit clean"),
	))
}

// runCaller builds the caller agent with the capability attached and runs
// one turn, returning the result text and the session transcript.
func runCaller(t *testing.T, exec enginea2a.Executor) (string, []engine.Message) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cap := &enginea2a.Capability{}
	cap.Store(exec, []enginea2a.AgentCard{{Name: "workspace-b", Skills: []enginea2a.Skill{{ID: "audit", Name: "Audit"}}}})

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := engine.Query(ctx, "delegate the audit to workspace-b",
		engine.WithWorkdir(t.TempDir()),
		engine.WithChatModel(callerScript()),
		engine.WithAgent2Agent(cap),
		// No human answers in a test: the delegation must run unattended.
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
	if res == nil {
		t.Fatal("no result event")
	}
	if res.IsError {
		t.Fatalf("caller run errored: %s", res.ErrorText)
	}
	return res.Text, s.Transcript()
}

// transcriptHas reports whether any transcript message's content contains
// the substring (tool results ride as messages too).
func transcriptHas(tr []engine.Message, substr string) bool {
	for _, m := range tr {
		if strings.Contains(m.Content, substr) {
			return true
		}
	}
	return false
}

// TestTwoAgentsInProcess walks the whole in-process chain: the caller's
// delegate tool reaches a real target engine turn and the reply lands in
// the caller's transcript.
func TestTwoAgentsInProcess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// The target is a real engine turn, scripted to answer.
	target := &targetExecutor{target: func(ctx context.Context, message string) (string, error) {
		s, err := engine.Query(ctx, message,
			engine.WithWorkdir(t.TempDir()),
			engine.WithChatModel(targetModel()),
		)
		if err != nil {
			return "", err
		}
		defer s.Close()
		for ev := range s.Events() {
			if ev.Type == engine.EventResult && ev.Result != nil && !ev.Result.IsError {
				return ev.Result.Text, nil
			}
		}
		return "", fmt.Errorf("target produced no result")
	}}

	text, tr := runCaller(t, target)
	if !strings.Contains(text, "A final") {
		t.Fatalf("caller result = %q", text)
	}
	if !transcriptHas(tr, "B done: audit clean") {
		t.Fatalf("delegation reply missing from caller transcript (%d messages)", len(tr))
	}
	got, _ := target.received.Load().([]string)
	if len(got) != 1 || !strings.Contains(got[0], "run the audit") {
		t.Fatalf("target received = %v", got)
	}
}

// TestTwoAgentsOverWire runs the same conversation through the JSON-RPC
// binding: the target engine sits behind NewJSONRPCServer, the caller's
// capability holds a RemoteAgent-backed executor.
func TestTwoAgentsOverWire(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	target := &targetExecutor{target: func(ctx context.Context, message string) (string, error) {
		s, err := engine.Query(ctx, message,
			engine.WithWorkdir(t.TempDir()),
			engine.WithChatModel(targetModel()),
		)
		if err != nil {
			return "", err
		}
		defer s.Close()
		for ev := range s.Events() {
			if ev.Type == engine.EventResult && ev.Result != nil && !ev.Result.IsError {
				return ev.Result.Text, nil
			}
		}
		return "", fmt.Errorf("target produced no result")
	}}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewJSONRPCServer(enginea2a.AgentCard{
		Name:      "workspace-b",
		URL:       "http://" + ln.Addr().String(),
		Streaming: true,
	}, target)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	remote, err := Dial(context.Background(), enginea2a.A2ARemoteSpec{Name: "workspace-b", CardURL: "http://" + ln.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	text, tr := runCaller(t, &remoteExecutor{agent: remote})
	if !strings.Contains(text, "A final") {
		t.Fatalf("caller result = %q", text)
	}
	if !transcriptHas(tr, "B done: audit clean") {
		t.Fatalf("wire reply missing from caller transcript (%d messages)", len(tr))
	}
	got, _ := target.received.Load().([]string)
	if len(got) != 1 || !strings.Contains(got[0], "run the audit") {
		t.Fatalf("wire target received = %v", got)
	}
}
