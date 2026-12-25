package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// recordingObservers records every firing of the three agent-side Go
// lifecycle observer families (mutex-guarded: ObserveResponse fires on
// detached goroutines).
type recordingObservers struct {
	mu            sync.Mutex
	responses     []string
	subStarted    []string
	subStopped    []string
	notifications []string
}

func (r *recordingObservers) ObserveResponse(_ context.Context, response string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses = append(r.responses, response)
}

func (r *recordingObservers) SubagentStarted(_ context.Context, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subStarted = append(r.subStarted, name)
}

func (r *recordingObservers) SubagentStopped(_ context.Context, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subStopped = append(r.subStopped, name)
}

func (r *recordingObservers) Notified(_ context.Context, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifications = append(r.notifications, message)
}

func (r *recordingObservers) snapshot() (responses, subStarted, subStopped, notifications []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.responses...),
		append([]string(nil), r.subStarted...),
		append([]string(nil), r.subStopped...),
		append([]string(nil), r.notifications...)
}

// TestResponseObserverFiresAsynchronouslyWithResponse: given a
// ResponseObserver (PostSampling's Go twin) and one model sample,
// When the run completes,
// Then the observer fires asynchronously (poll for the detached goroutine)
// carrying the sampled response text — and no other family fires.
func TestResponseObserverFiresAsynchronouslyWithResponse(t *testing.T) {
	rec := &recordingObservers{}
	a, err := New(Config{
		Model:             language.NewFakeChatModel(language.WithResponses(messages.AI("sampled response"))),
		Registry:          tools.NewRegistry(t.TempDir()),
		SystemPrompt:      "t",
		PermissionMode:    config.ModeBypass,
		ResponseObservers: []ResponseObserver{rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		responses, _, _, _ := rec.snapshot()
		return len(responses) == 1
	}, "ResponseObserver firing")
	responses, subStarted, subStopped, notifications := rec.snapshot()
	if len(responses) != 1 || responses[0] != "sampled response" {
		t.Fatalf("observed responses = %v", responses)
	}
	if len(subStarted) != 0 || len(subStopped) != 0 || len(notifications) != 0 {
		t.Fatalf("unrelated families fired: started=%v stopped=%v notified=%v", subStarted, subStopped, notifications)
	}
}

// TestSubagentLifecycleObserversFireWithNames: given a parent configured
// with SubagentObservers and a foreground Task,
// When the task runs through the Send fan-out,
// Then SubagentStarted fires before the subagent's round and
// SubagentStopped after its report, both carrying the resolved agent name —
// which also proves the observers reached the child agent (the fan-out
// fires them from the child's own nodes).
func TestSubagentLifecycleObserversFireWithNames(t *testing.T) {
	rec := &recordingObservers{}
	a, err := New(Config{
		Model:             &taskCallModel{args: taskArgs{Description: "observed work"}},
		SubagentModel:     language.NewFakeChatModel(language.WithResponses(messages.AI("report body"))),
		Registry:          tools.NewRegistry(t.TempDir()),
		SystemPrompt:      "t",
		PermissionMode:    config.ModeBypass,
		SubagentObservers: []SubagentLifecycleObserver{rec},
	})
	if err != nil {
		t.Fatal(err)
	}

	final := runTaskViaGraph(t, a, "thread-go-subagent-lifecycle")
	res, ok := taskResultFor(final, "t0")
	if !ok || res.Content != "report body" {
		t.Fatalf("report = %q, ok=%v (transcript %v)", res.Content, ok, final)
	}
	_, subStarted, subStopped, _ := rec.snapshot()
	if len(subStarted) != 1 || subStarted[0] != "general" {
		t.Fatalf("SubagentStarted firings = %v, want [general]", subStarted)
	}
	if len(subStopped) != 1 || subStopped[0] != "general" {
		t.Fatalf("SubagentStopped firings = %v, want [general]", subStopped)
	}
}

// TestNotificationObserverFiresOnPermissionInterrupt: given a
// default-mode Write call and a NotificationObserver,
// When the run pauses on the permission interrupt,
// Then Notified fires exactly once with "permission required: Write"
// immediately before the pause — the Notification Go twin at the same
// emission point as its shell hook.
func TestNotificationObserverFiresOnPermissionInterrupt(t *testing.T) {
	rec := &recordingObservers{}
	a, err := New(Config{
		Model: language.NewFakeChatModel(
			language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
			language.WithResponses(
				messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
					{ID: "w1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
				}},
				messages.AI("written"),
			),
		),
		Registry:              tools.NewRegistry(t.TempDir()),
		SystemPrompt:          "t",
		PermissionMode:        config.ModeDefault,
		NotificationObservers: []NotificationObserver{rec},
	})
	if err != nil {
		t.Fatal(err)
	}

	intrs, _ := pumpStream(t, a.Stream(t.Context(), []messages.Message{messages.Human("write it")}, "thread-go-notify"))
	if len(intrs) != 1 {
		t.Fatalf("interrupts = %d, want 1", len(intrs))
	}
	if req, ok := decodeInterruptPayload(intrs[0].Value).(ApprovalRequest); !ok || len(req.Asks) != 1 || req.Asks[0].ToolName != "Write" {
		t.Fatalf("interrupt payload = %#v, want an ApprovalRequest with one Write ask", DecodeInterruptValue(intrs[0].Value))
	}
	_, _, _, notifications := rec.snapshot()
	if len(notifications) != 1 || notifications[0] != "permission required: Write" {
		t.Fatalf("Notified firings = %v, want [permission required: Write]", notifications)
	}
}

// TestSubagentsInheritGoLifecycleObservers: given a parent configured
// with all three agent-side observer families,
// When a subagent is built,
// Then the child carries the same observer slices — observation does not
// stop at the Task boundary (the middleware-stack precedent).
func TestSubagentsInheritGoLifecycleObservers(t *testing.T) {
	rec := &recordingObservers{}
	a, err := New(Config{
		Model:                 language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:              tools.NewRegistry(t.TempDir()),
		SystemPrompt:          "t",
		ResponseObservers:     []ResponseObserver{rec},
		SubagentObservers:     []SubagentLifecycleObserver{rec},
		NotificationObservers: []NotificationObserver{rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.newSubagent(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(child.responseObservers) != len(a.responseObservers) {
		t.Fatalf("child response observers = %d, want %d (inherited)", len(child.responseObservers), len(a.responseObservers))
	}
	if len(child.subagentObservers) != len(a.subagentObservers) {
		t.Fatalf("child subagent observers = %d, want %d (inherited)", len(child.subagentObservers), len(a.subagentObservers))
	}
	if len(child.notificationObservers) != len(a.notificationObservers) {
		t.Fatalf("child notification observers = %d, want %d (inherited)", len(child.notificationObservers), len(a.notificationObservers))
	}
}

// TestZeroGoLifecycleObserversLeaveRunUnchanged: given an agent with no
// observer configured,
// When a run executes,
// Then it completes exactly as the un-instrumented path (the observers
// are pure seams: nothing fires, nothing fails).
func TestZeroGoLifecycleObserversLeaveRunUnchanged(t *testing.T) {
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("plain reply"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-zero-observers")
	if err != nil {
		t.Fatal(err)
	}
	if lastAIText(out) != "plain reply" {
		t.Fatalf("final reply = %q, want %q", lastAIText(out), "plain reply")
	}
}
