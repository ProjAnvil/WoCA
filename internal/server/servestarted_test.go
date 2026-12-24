package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/slashcmds"
)

// errorLimiter makes every model call fail, so runs end in the runner's error
// path instead of a normal completion.
type errorLimiter struct{ err error }

func (l errorLimiter) Acquire(context.Context, bool) (bool, error) { return false, l.err }

func newFailingAgent(t *testing.T) *agent.Agent {
	t.Helper()
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithRateLimiter(errorLimiter{err: errors.New("model offline")}),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		RecursionLimit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// streamRunEvents subscribes to a run's SSE stream and returns the terminal
// event (type + data), failing on stream end before one arrives.
func streamTerminalEvent(t *testing.T, base, runID string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before a terminal event")
		}
		if ev.Type == "done" || ev.Type == "error" {
			return ev.Type, ev.Data
		}
	}
}

// waitForRunInterrupt subscribes and returns once the run parks at an
// interrupt. The response and its scanner stay with the caller: the SAME
// scanner must keep reading the stream (a fresh scanner would miss events the
// first one buffered ahead).
func waitForRunInterrupt(t *testing.T, base, runID string) (*http.Response, *bufio.Scanner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel) // the request outlives this helper
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/runs/"+runID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			resp.Body.Close()
			t.Fatal("stream ended before interrupt")
		}
		if ev.Type == "interrupt" {
			return resp, sc
		}
		if ev.Type == "done" || ev.Type == "error" {
			resp.Body.Close()
			t.Fatalf("run ended before parking: %s %s", ev.Type, ev.Data)
		}
	}
}

// Given a Serve serving on a port and its context cancelled shortly after,
// When cancellation lands,
// Then Serve returns nil (a graceful shutdown, not an error) within bounds.
func TestServeGracefulShutdown(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() { errCh <- s.Serve(ctx, "127.0.0.1:0") }()

	// Give the listener a moment, then cancel: Serve must return nil.
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after context cancellation")
	}
}

// Given Serve pointed at an invalid address (no network egress),
// When ListenAndServe fails immediately,
// Then Serve surfaces the listen error rather than treating it as shutdown.
func TestServeListenError(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	// An invalid port fails ListenAndServe immediately (no network egress);
	// Serve must surface the error rather than treating it as shutdown.
	err := s.Serve(t.Context(), "127.0.0.1:-1")
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve on bad addr = %v, want a listen error", err)
	}
}

// Given a model whose every call fails,
// When a run streams to its terminal event,
// Then the terminal is an error event carrying the model failure.
func TestRunModelErrorEmitsErrorEvent(t *testing.T) {
	s := New(Config{Agent: newFailingAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, _ := createRun(t, ts.URL, "")
	typ, data := streamTerminalEvent(t, ts.URL, runID)
	if typ != "error" || !strings.Contains(data, "model offline") {
		t.Fatalf("terminal event = %s %s, want error mentioning the model failure", typ, data)
	}
}

// Given a run parked at an interrupt (an unknown run's cancel 404s, the
// live one's succeeds),
// When the run is cancelled,
// Then it finishes with a "done" event flagged cancelled:true — not an
// error — and the payload carries the user_stop reason next to cancelled
// (cancel-semantics gap 2: the live UI distinguishes stop reasons without
// waiting for the reload's tag).
func TestRunCancelWhileParked(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, _ := createRun(t, ts.URL, "")
	_, sc := waitForRunInterrupt(t, ts.URL, runID)

	// Cancelling an unknown run 404s; cancelling the live one succeeds.
	if err := postJSON(t, ts.URL+"/api/runs/run-999999/cancel", ""); err == nil {
		t.Fatal("cancel unknown run should 404")
	}
	if err := postJSON(t, ts.URL+"/api/runs/"+runID+"/cancel", ""); err != nil {
		t.Fatal(err)
	}
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before done")
		}
		if ev.Type == "error" {
			t.Fatalf("cancelled run errored: %s", ev.Data)
		}
		if ev.Type == "done" {
			if !strings.Contains(ev.Data, `"cancelled":true`) {
				t.Fatalf("done payload = %s, want cancelled:true", ev.Data)
			}
			// The done payload carries the stop cause next to cancelled
			// (cancel-semantics gap 2: the live UI distinguishes stop
			// reasons without waiting for the reload's tag).
			if !strings.Contains(ev.Data, `"reason":"`+StopReasonUser+`"`) {
				t.Fatalf("done payload = %s, want reason user_stop", ev.Data)
			}
			return
		}
	}
}

// Given interrupt values of every kind (unknown, permission, ask, plan,
// subagent-wrapped permission),
// When each parks and is answered,
// Then unknown values error outright, every known kind parks under its
// recorded kind with a payload, a malformed answer errors leaving the
// interrupt parked, and the proper answer resumes it.
func TestHandleInterruptParksEachKind(t *testing.T) {
	mkRun := func() (*Run, context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		return newRun("ir", nil, ctx, cancel), cancel
	}

	// Unknown interrupt values are rejected outright.
	r0, cancel0 := mkRun()
	defer cancel0()
	if _, err := r0.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "i0", Value: 42}}); err == nil {
		t.Fatal("unknown interrupt value should error")
	}

	cases := []struct {
		value  any
		kind   string
		answer string
	}{
		{agent.PermissionRequest{}, "permission", `{"approve":true}`},
		{agent.AskUserRequest{}, "ask", `{"answers":["A"]}`},
		{agent.PlanApprovalRequest{}, "plan", `{"approve":false}`},
		{agent.SubagentInterrupt{Subagent: "r", Inner: agent.PermissionRequest{ToolName: "Write"}}, "permission", `{"approve":true}`},
	}
	for _, c := range cases {
		r, cancel := mkRun()
		got := make(chan any, 1)
		go func() {
			v, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "i1", Value: c.value}})
			if err != nil {
				got <- err
			} else {
				got <- v
			}
		}()
		waitPending(t, r)

		// The kind is recorded on the parked state.
		r.mu.Lock()
		kind, payload := r.pending.cards[0].kind, r.pending.cards[0].payload
		r.mu.Unlock()
		if kind != c.kind || payload == nil {
			t.Fatalf("pending = %s %v, want kind %q", kind, payload, c.kind)
		}

		// A malformed answer leaves the interrupt parked and returns an error.
		if err := r.answer([]byte("not json")); err == nil {
			t.Fatalf("%s: malformed answer should error", c.kind)
		}
		if err := r.answer([]byte(c.answer)); err != nil {
			t.Fatalf("%s: answer: %v", c.kind, err)
		}
		select {
		case v := <-got:
			if err, ok := v.(error); ok {
				t.Fatalf("%s: handleInterrupt: %v", c.kind, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: interrupt never resumed", c.kind)
		}
		cancel()
	}
}

// Given a subagent-wrapped permission interrupt,
// When it parks and is answered,
// Then the payload stays flat for the frontend — the permission fields plus
// the subagent name as an extra flat field, no nesting — and the approve
// body resumes it.
func TestHandleInterruptSubagentFlatPayload(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := newRun("ir", nil, ctx, cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "i2", Value: agent.SubagentInterrupt{
			Subagent: "reviewer",
			Inner:    agent.PermissionRequest{ToolName: "Write", Reason: "edit", IsReadOnly: true},
		}}})
	}()
	waitPending(t, r)

	r.mu.Lock()
	kind, payload := r.pending.cards[0].kind, r.pending.cards[0].payload
	r.mu.Unlock()
	if kind != "permission" {
		t.Fatalf("kind = %q, want permission", kind)
	}
	// The frontend renders the permission payload flat (tool_name etc.);
	// the subagent name rides along as an extra flat field, no nesting.
	m, ok := payload.(map[string]any)
	if !ok {
		t.Fatalf("payload type = %T, want flat map", payload)
	}
	if m["subagent"] != "reviewer" || m["tool_name"] != "Write" || m["reason"] != "edit" || m["is_read_only"] != true {
		t.Fatalf("payload = %#v", m)
	}
	if _, nested := m["inner"]; nested {
		t.Fatalf("payload should be flat for the frontend, got nested: %#v", m)
	}
	if err := r.answer([]byte(`{"approve":true}`)); err != nil {
		t.Fatal(err)
	}
	<-done
}

// Given the Task-5 ask envelope parked every which way (audit M4),
// When single-ask, multi-ask and legacy-body answers land,
// Then a single ask parks under its LEGACY kind with the flat payload plus
// embedded asks (the current InterruptModal keeps working), plan and
// ask_user park under their legacy kinds, a multi-ask envelope parks as
// "approvals" decoding per-ask decisions into an ApprovalAnswer, and the
// legacy {approve} body fans out to every ask failing closed.
func TestHandleInterruptApprovalEnvelope(t *testing.T) {
	mkRun := func() (*Run, context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		return newRun("ar", nil, ctx, cancel), cancel
	}

	bashAsk := agent.Ask{
		CallID: "b1", ToolName: "Bash", ToolArgs: map[string]any{"command": "make"},
		Reason: "Run command: make", Origin: agent.OriginMain, SessionRuleKey: "bash:make*",
	}
	planAsk := agent.Ask{CallID: "e1", ToolName: "ExitPlanMode", Plan: "the plan", Origin: agent.OriginMain}
	askUser := agent.Ask{
		CallID: "q1", ToolName: "AskUserQuestion", Origin: agent.OriginMain,
		Questions: []tools.Question{{Question: "which?"}},
	}

	t.Run("single permission ask keeps the legacy flat card", func(t *testing.T) {
		r, cancel := mkRun()
		defer cancel()
		got := make(chan any, 1)
		go func() {
			v, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "c1", Value: agent.ApprovalRequest{Asks: []agent.Ask{bashAsk}}}})
			got <- any(err)
			_ = v
		}()
		waitPending(t, r)
		r.mu.Lock()
		kind, payload := r.pending.cards[0].kind, r.pending.cards[0].payload
		r.mu.Unlock()
		if kind != "permission" {
			t.Fatalf("kind = %q, want permission", kind)
		}
		m, ok := payload.(map[string]any)
		if !ok {
			t.Fatalf("payload = %T, want flat map", payload)
		}
		if m["tool_name"] != "Bash" || m["reason"] != "Run command: make" {
			t.Fatalf("flat fields = %#v", m)
		}
		if _, hasAsks := m["asks"]; !hasAsks {
			t.Fatalf("payload lacks the embedded asks: %#v", m)
		}
		// The legacy body still answers it (the graph-side scalar fallback).
		if err := r.answer([]byte(`{"approve":true}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-got:
			if err != nil {
				t.Fatalf("handleInterrupt: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("interrupt never resumed")
		}
	})

	t.Run("single plan and ask_user asks park under their legacy kinds", func(t *testing.T) {
		for _, tc := range []struct {
			ask  agent.Ask
			kind string
		}{{planAsk, "plan"}, {askUser, "ask"}} {
			r, cancel := mkRun()
			got := make(chan any, 1)
			go func() {
				v, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "c1", Value: agent.ApprovalRequest{Asks: []agent.Ask{tc.ask}}}})
				got <- any(err)
				_ = v
			}()
			waitPending(t, r)
			r.mu.Lock()
			kind := r.pending.cards[0].kind
			r.mu.Unlock()
			if kind != tc.kind {
				t.Fatalf("kind = %q, want %q", kind, tc.kind)
			}
			if tc.kind == "plan" {
				if err := r.answer([]byte(`{"approve":true}`)); err != nil {
					t.Fatal(err)
				}
			} else if err := r.answer([]byte(`{"answers":["a"]}`)); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-got:
				if err != nil {
					t.Fatalf("handleInterrupt: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("interrupt never resumed")
			}
			cancel()
		}
	})

	t.Run("multi-ask envelope parks as approvals and decodes per-ask answers", func(t *testing.T) {
		r, cancel := mkRun()
		defer cancel()
		got := make(chan any, 1)
		go func() {
			v, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "c1", Value: agent.ApprovalRequest{Asks: []agent.Ask{bashAsk, planAsk}}}})
			if err != nil {
				got <- err
			} else {
				got <- v
			}
		}()
		waitPending(t, r)
		r.mu.Lock()
		kind := r.pending.cards[0].kind
		r.mu.Unlock()
		if kind != "approvals" {
			t.Fatalf("kind = %q, want approvals", kind)
		}
		if err := r.answer([]byte(`{"answers":{"b1":{"outcome":"allow","grant":"session"},"e1":{"outcome":"deny"}}}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case v := <-got:
			ans, ok := v.(agent.ApprovalAnswer)
			if !ok {
				t.Fatalf("resume value = %T, want ApprovalAnswer", v)
			}
			if d := ans.Decisions["b1"]; d.Outcome != agent.OutcomeAllow || d.Grant != agent.GrantSession {
				t.Fatalf("b1 decision = %+v", d)
			}
			if d := ans.Decisions["e1"]; d.Outcome != agent.OutcomeDeny {
				t.Fatalf("e1 decision = %+v", d)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("interrupt never resumed")
		}
	})

	t.Run("legacy approve body fans out to every ask, failing closed", func(t *testing.T) {
		r, cancel := mkRun()
		defer cancel()
		got := make(chan any, 1)
		go func() {
			v, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{ID: "c1", Value: agent.ApprovalRequest{Asks: []agent.Ask{bashAsk, planAsk}}}})
			if err != nil {
				got <- err
			} else {
				got <- v
			}
		}()
		waitPending(t, r)
		if err := r.answer([]byte(`{"approve":false}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case v := <-got:
			ans, ok := v.(agent.ApprovalAnswer)
			if !ok {
				t.Fatalf("resume value = %T, want ApprovalAnswer", v)
			}
			for _, id := range []string{"b1", "e1"} {
				if d := ans.Decisions[id]; d.Outcome != agent.OutcomeDeny {
					t.Fatalf("%s decision = %+v, want deny", id, d)
				}
			}
		case <-time.After(5 * time.Second):
			t.Fatal("interrupt never resumed")
		}
	})
}

// waitPending blocks until the run has a parked interrupt.
func waitPending(t *testing.T, r *Run) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		p := r.pending
		r.mu.Unlock()
		if p != nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("interrupt never parked")
}

// noFlushWriter is an http.ResponseWriter without Flush, exercising the
// streaming-unsupported branch of the events endpoint.
type noFlushWriter struct {
	header http.Header
	status int
	buf    strings.Builder
}

func (w *noFlushWriter) Header() http.Header         { return w.header }
func (w *noFlushWriter) Write(b []byte) (int, error) { return w.buf.Write(b) }
func (w *noFlushWriter) WriteHeader(code int)        { w.status = code }

// Given an unknown run, a ResponseWriter that cannot flush, and an event
// whose data cannot be marshaled,
// When the events endpoint serves each,
// Then the unknown run is 404 before streaming setup, the non-flusher is
// 500, and the unmarshalable event ends the stream silently without being
// emitted.
func TestHandleEventsDegradedPaths(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Unknown run id: 404 before any streaming setup.
	resp, err := http.Get(ts.URL + "/api/runs/run-unknown/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown run events status = %d, want 404", resp.StatusCode)
	}

	// A ResponseWriter that cannot flush: 500.
	run := newRun("noflush", nil, t.Context(), func() {})
	s.registerRun(run.id, run)
	req := httptest.NewRequest(http.MethodGet, "/api/runs/noflush/events", nil)
	req.SetPathValue("id", run.id)
	w := &noFlushWriter{header: http.Header{}}
	s.handleEvents(w, req)
	if w.status != http.StatusInternalServerError {
		t.Fatalf("non-flusher status = %d, want 500", w.status)
	}

	// An event whose data cannot be marshaled ends the stream silently.
	bad := newRun("baddata", nil, t.Context(), func() {})
	bad.emit(Event{Type: "boom", Data: map[string]any{"ch": make(chan int)}})
	s.registerRun(bad.id, bad)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	getReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/runs/baddata/events", nil)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(getResp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	if _, ok := readSSEEvent(sc); ok {
		t.Fatal("unmarshalable event should end the stream without emitting it")
	}
	getResp.Body.Close()
}

// Given a client subscribed to a live parked run,
// When the client disconnects (request ctx cancelled),
// Then the handler's select observes ctx.Done and tears the stream down.
func TestHandleEventsClientDisconnect(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, _ := createRun(t, ts.URL, "")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/runs/"+runID+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for {
		ev, ok := readSSEEvent(sc)
		if !ok {
			t.Fatal("stream ended before interrupt")
		}
		if ev.Type == "interrupt" {
			break
		}
		if ev.Type == "done" || ev.Type == "error" {
			t.Fatalf("run ended early: %s %s", ev.Type, ev.Data)
		}
	}
	// Disconnect: the handler's select must observe ctx.Done.
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := resp.Body.Read(make([]byte, 1)); err != nil {
			return // connection torn down — handler exited
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("stream stayed open after client disconnect")
}

// Given the answer endpoint facing an unknown run, an idle run, and a body
// that fails mid-read,
// When answers are posted,
// Then the unknown run is 404, the interrupt-less run is 400, and the
// failing body is 400 without a panic.
func TestAnswerEndpointErrors(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Unknown run: 404.
	resp, err := http.Post(ts.URL+"/api/runs/run-none/answer", "application/json",
		strings.NewReader(`{"answers":["A"]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("answer unknown run status = %d, want 404", resp.StatusCode)
	}

	// A registered-but-not-started run has no pending interrupt: 400.
	run := newRun("idle-run", nil, t.Context(), func() {})
	s.registerRun(run.id, run)
	resp, err = http.Post(ts.URL+"/api/runs/idle-run/answer", "application/json",
		strings.NewReader(`{"answers":["A"]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("answer without interrupt status = %d, want 400", resp.StatusCode)
	}

	// A body that fails mid-read is a 400, not a panic.
	failing := httptest.NewRequest(http.MethodPost, "/api/runs/idle-run/answer", errReader{})
	failing.SetPathValue("id", run.id)
	w := httptest.NewRecorder()
	s.handleAnswer(w, failing)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("failing body status = %d, want 400", w.Code)
	}
}

// errReader always fails, to exercise request-body read errors.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("body boom") }

// Given a run built without a cancel func,
// When it is cancelled in-process and through the endpoint,
// Then neither panics and the cancel answers 200.
func TestCancelRunWithoutCancelFunc(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	// A run built without a cancel func must not panic on cancel.
	run := newRun("nil-cancel", nil, t.Context(), nil)
	s.registerRun(run.id, run)
	run.cancelRun(StopReasonUser)

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	resp, err := http.Post(ts.URL+"/api/runs/nil-cancel/cancel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel nil-cancel run status = %d, want 200", resp.StatusCode)
	}
}

// Given a queued-input endpoint, When a malformed JSON body is posted,
// Then it answers 400.
func TestQueueInputBadJSON(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	runID, _ := createRun(t, ts.URL, "")
	resp, err := http.Post(ts.URL+"/api/runs/"+runID+"/input", "application/json",
		strings.NewReader(`{not json`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad input JSON status = %d, want 400", resp.StatusCode)
	}
}

// Given run-creation bodies with bad JSON, an empty prompt, too many
// attachments and invalid base64,
// When each is posted,
// Then every one is rejected with 400.
func TestCreateRunValidation(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	post := func(body string) int {
		resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(`{not json`); code != http.StatusBadRequest {
		t.Fatalf("bad JSON status = %d, want 400", code)
	}
	if code := post(`{"prompt":"  "}`); code != http.StatusBadRequest {
		t.Fatalf("empty prompt status = %d, want 400", code)
	}
	// More than maxAttachments attachments.
	atts := make([]string, maxAttachments+1)
	for i := range atts {
		atts[i] = `{"name":"a.png","mime_type":"image/png","data":"YQ=="}`
	}
	body := `{"prompt":"x","attachments":[` + strings.Join(atts, ",") + `]}`
	if code := post(body); code != http.StatusBadRequest {
		t.Fatalf("too many attachments status = %d, want 400", code)
	}
	// Valid MIME but invalid base64.
	if code := post(`{"prompt":"x","attachments":[{"name":"a.png","mime_type":"image/png","data":"!!!"}]}`); code != http.StatusBadRequest {
		t.Fatalf("bad base64 status = %d, want 400", code)
	}
}

// Given a file written and modified across two turns, then its parent dir
// replaced by a regular file so the /undo restore cannot hit the disk,
// When /undo runs,
// Then the harness error surfaces in the streamed output with an Error:
// prefix instead of failing the run.
func TestUndoCommandErrorPath(t *testing.T) {
	dir := t.TempDir()
	nested := dir + "/nested"
	target := nested + "/out.txt"
	// Two turns: create the file, then modify it (recording a non-nil
	// "before" state the undo must restore).
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "1", Name: "Write", Args: map[string]any{
					"file_path": target,
					"content":   "v1",
				}},
			}},
			messages.AI("wrote v1"),
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "2", Name: "Write", Args: map[string]any{
					"file_path": target,
					"content":   "v2",
				}},
			}},
			messages.AI("wrote v2"),
		),
	)
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(dir),
		SystemPrompt:   "test",
		WorkDir:        dir,
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(Config{Agent: a, Static: fstest.MapFS{}, Logger: zerolog.Nop()}).Handler())
	defer ts.Close()

	postRun := func(prompt string) string {
		resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(`{"prompt":"`+prompt+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		var created struct {
			RunID string `json:"run_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return driveCommandRun(t, ts.URL, created.RunID)
	}
	postRun("write v1")
	postRun("write v2")
	if data, _ := os.ReadFile(target); string(data) != "v2" {
		t.Fatalf("target = %q, want v2 before undo", data)
	}

	// Replace the parent dir with a regular file: restoring v1 must fail.
	if err := os.RemoveAll(nested); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("blocker"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := postRun("/undo")
	if !strings.Contains(out, "Error:") {
		t.Fatalf("/undo output = %q, want an Error: prefix", out)
	}
}

// Given the static and session handlers at their edges,
// When a non-GET hits a static path, an unknown session is fetched, and
// fileExists runs on the root path,
// Then the mutation is 404 (no SPA fallback), the unknown session yields an
// empty [] transcript rather than 404, and fileExists degenerates to true.
func TestSessionAndStaticHandlerEdges(t *testing.T) {
	static := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("app")}}
	s := New(Config{Agent: newTestAgent(t), Static: static, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Non-GET static requests are 404 (no SPA fallback for mutations).
	resp, err := http.Post(ts.URL+"/some/path", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST static status = %d, want 404", resp.StatusCode)
	}

	// An unknown session id yields an empty transcript, not 404.
	resp, err = http.Get(ts.URL + "/api/sessions/never-seen")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sess struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil {
		t.Fatal(err)
	}
	if sess.Messages == nil {
		t.Fatal("messages should serialize as [], not null")
	}

	// fileExists degenerates to true for the root path.
	if !s.fileExists("") {
		t.Fatal("fileExists(\"\") = false, want true")
	}
}

// Given a server with no persistence and one whose session dir is a
// regular file,
// When /api/sessions is listed on both,
// Then the first returns [] rather than null, and the unreadable dir
// degrades to a 200 empty list (list reads only the in-memory index).
func TestListSessionsDegradedPaths(t *testing.T) {
	// No persistence: the list endpoint returns [] rather than null.
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	var list []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if list == nil {
		t.Fatal("session list should be [], not null")
	}

	// A session dir that is a regular file no longer breaks listing: list()
	// reads only the in-memory index (zero filesystem access at request
	// time), so it degrades to an empty 200 list.
	file := t.TempDir() + "/not-a-dir"
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), SessionDir: file})
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()
	resp2, err := http.Get(ts2.URL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	var empty []json.RawMessage
	if err := json.NewDecoder(resp2.Body).Decode(&empty); err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || empty == nil {
		t.Fatalf("unreadable session dir: status = %d list = %v, want 200 []", resp2.StatusCode, empty)
	}
}

// Given no workdir configured, When GET /api/workspace is served,
// Then the tree renders as JSON null.
func TestWorkspaceTreeEmptyWithoutWorkDir(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/workspace")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(raw)) != "null" {
		t.Fatalf("workspace tree = %s, want null", raw)
	}
}

// Given a skill named exactly like a builtin command,
// When completions are listed,
// Then the builtin shadows the skill — one "goal" entry, the skill not
// duplicating it.
func TestCompletionsBuiltinShadowsSkill(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	// A skill named like a builtin command must not duplicate the entry.
	s.agent.SetSkills([]skills.Skill{{Name: "goal", Description: "shadowed"}})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/completions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Skills []struct {
			Name string `json:"name"`
		} `json:"skills"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	count, found := 0, false
	for _, e := range got.Skills {
		if e.Name == "goal" {
			count++
			found = true
		}
	}
	if !found || count != 1 {
		t.Fatalf("builtin %q appears %d times (found=%v), want exactly the builtin entry", "goal", count, found)
	}
	if len(got.Skills) != len(slashcmds.Builtin()) {
		t.Fatalf("skills count = %d, want %d (shadowed skill skipped)", len(got.Skills), len(slashcmds.Builtin()))
	}
}

// Given a 250-rune prompt preview and a short one,
// When previewForLog bounds them,
// Then the long one truncates to 200 runes plus an ellipsis and the short
// one passes through unchanged.
func TestPreviewForLogTruncates(t *testing.T) {
	long := strings.Repeat("あ", 250)
	got := previewForLog(long)
	if want := strings.Repeat("あ", 200) + "…"; got != want {
		t.Fatalf("previewForLog len = %d, want %d runes + ellipsis", len([]rune(got)), 201)
	}
	if got := previewForLog("short"); got != "short" {
		t.Fatalf("previewForLog(short) = %q", got)
	}
}

// Given an attachment with valid base64 decoding past maxAttachmentBytes,
// When the run is created,
// Then it is rejected 400 before the run starts.
func TestAttachmentSizeLimit(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Valid base64 but more than maxAttachmentBytes decoded bytes across the
	// attachments: rejected before the run starts.
	data := base64.StdEncoding.EncodeToString(make([]byte, maxAttachmentBytes+1024))
	body := fmt.Sprintf(`{"prompt":"x","attachments":[{"name":"big.png","mime_type":"image/png","data":%q}]}`, data)
	resp, err := http.Post(ts.URL+"/api/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized attachments status = %d, want 400", resp.StatusCode)
	}
}

// failFlushWriter flushes fine but fails every write, exercising the SSE
// write-error branch.
type failFlushWriter struct{ header http.Header }

func (w *failFlushWriter) Header() http.Header       { return w.header }
func (w *failFlushWriter) Write([]byte) (int, error) { return 0, errors.New("write boom") }
func (w *failFlushWriter) WriteHeader(int)           {}
func (w *failFlushWriter) Flush()                    {}

// Given a ResponseWriter whose every write fails (the SSE write-error
// branch) and a run with an emitted event,
// When the events handler serves it,
// Then it returns without panicking.
func TestHandleEventsWriteError(t *testing.T) {
	s := New(Config{Static: fstest.MapFS{}, Logger: zerolog.Nop()})
	run := newRun("write-fail", nil, t.Context(), func() {})
	run.emit(Event{Type: "delta", Data: map[string]any{"text": "hi"}})
	s.registerRun(run.id, run)

	req := httptest.NewRequest(http.MethodGet, "/api/runs/write-fail/events", nil)
	req.SetPathValue("id", run.id)
	w := &failFlushWriter{header: http.Header{}}
	s.handleEvents(w, req) // must return without panicking on the failed write
}

// Given a file over the workspace preview cap,
// When the file endpoint fetches it,
// Then it answers 413 Request Entity Too Large.
func TestWorkspaceFileTooLargeEndpoint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "huge.txt"), make([]byte, workspaceMaxFilePreview+1), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: dir})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/workspace/file?path=huge.txt")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized preview status = %d, want 413", resp.StatusCode)
	}
}

// Given an http.Server the caller already started and ServeStarted driving
// it (the shutdown half `Serve` uses internally),
// When the server answers health checks until the ctx is cancelled,
// Then cancellation stops admission, returns nil after a graceful shutdown,
// and the serve goroutine reports ErrServerClosed.
func TestServeStartedShutdown(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: t.TempDir()})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: s.Handler()}
	serveErr := make(chan error, 1)
	go func() { serveErr <- hs.Serve(ln) }()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.ServeStarted(ctx, hs, serveErr) }()

	// The server answers until the context is cancelled; cancellation
	// returns a nil error after a graceful shutdown.
	healthURL := "http://" + ln.Addr().String() + "/api/health"
	resp, err := http.Get(healthURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %d, want 200", resp.StatusCode)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeStarted returned %v, want nil", err)
	}
	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("serve goroutine error = %v, want ErrServerClosed", err)
		}
	default:
		t.Fatal("server still running after ServeStarted returned")
	}
}

// previewForLog bounds a prompt preview in observability events; it lives
// with its only caller (this test).
func previewForLog(s string) string {
	r := []rune(s)
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
