package server

import (
	"context"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/tools"
)

// Given a run emitting three events,
// When each is emitted,
// Then history carries them with monotonically increasing seqs 1,2,3.
func TestEmitAssignsMonotonicSeq(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}}
	r.emit(Event{Type: "delta", Data: map[string]any{"text": "a"}})
	r.emit(Event{Type: "delta", Data: map[string]any{"text": "b"}})
	r.emit(Event{Type: "done", Data: map[string]any{}})
	if len(r.history) != 3 || r.history[0].Seq != 1 || r.history[1].Seq != 2 || r.history[2].Seq != 3 {
		t.Fatalf("seqs = %+v, want 1,2,3", r.history)
	}
}

// Given four emitted events and a subscriber joining at seq 2,
// When subscribeSince replays the tail,
// Then no gap is reported and the first replayed frame is seq 3.
func TestSubscribeSinceReplaysTail(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}}
	for i := range 4 {
		r.emit(Event{Type: "delta", Data: map[string]any{"i": i}})
	}
	sub, gap := r.subscribeSince(2)
	if gap {
		t.Fatal("unexpected gap")
	}
	defer r.unsubscribe(sub)
	first := <-sub.ch
	if first.Seq != 3 {
		t.Fatalf("first replayed seq = %d, want 3", first.Seq)
	}
}

// Given a run whose retained history starts past the subscriber's last seen
// seq,
// When subscribeSince is called,
// Then it reports a gap (the missed events are no longer visible).
func TestSubscribeSinceGap(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}}
	r.history = append(r.history, Event{Type: "delta", Seq: 41}, Event{Type: "delta", Seq: 42})
	r.seq = 42
	_, gap := r.subscribeSince(10) // 11..40 are no longer visible
	if !gap {
		t.Fatal("want gap=true when lastSeq falls outside retained history")
	}
}

// Given a subscriber whose unbuffered channel is always full,
// When an event is emitted,
// Then the delivery is dropped and the drop counter records 1.
func TestEmitDropCounter(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}}
	full := &subscriber{ch: make(chan Event)} // unbuffered → always full
	r.subs[full] = struct{}{}
	r.emit(Event{Type: "delta", Data: map[string]any{}})
	if n := r.droppedCount(); n != 1 {
		t.Fatalf("dropped = %d, want 1", n)
	}
}

// Given a parked approval nobody answers and a tiny parkedRunTTL,
// When the TTL lapses,
// Then the park returns a ctx error, the run's context is cancelled, and a
// timeout event lands in history.
func TestParkTimesOut(t *testing.T) {
	old := parkedRunTTL
	parkedRunTTL = 50 * time.Millisecond
	defer func() { parkedRunTTL = old }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &Run{id: "test", ctx: ctx, cancel: cancel, subs: map[*subscriber]struct{}{}}
	done := make(chan error, 1)
	go func() {
		cards := []parkedCard{{id: "p1", kind: "permission", payload: map[string]any{"tool_name": "Write"}}}
		reply := make(chan any, 1)
		r.mu.Lock()
		r.pending = &interruptState{cards: cards, reply: reply}
		r.mu.Unlock()
		_, err := r.waitParked(cards, reply) // no answer until timeout
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("park returned nil error after TTL, want ctx error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("park did not return after TTL")
	}
	if ctx.Err() == nil {
		t.Fatal("park TTL should cancel the run ctx")
	}
	var sawTimeout bool
	for _, ev := range r.history {
		if ev.Type == "timeout" {
			sawTimeout = true
		}
	}
	if !sawTimeout {
		t.Fatal("want timeout event in history")
	}
}

// Given four pending cards (two sharing a rule key, one with a different
// key, one ask card),
// When one card's ask is granted for the session,
// Then every same-rule-key sibling auto-allows in the resume (their ask
// decisions predate the grant and cannot re-evaluate it) while the
// different-key and ask/plan cards stay pending.
func TestSessionGrantCollapsesSameKeyPendingCards(t *testing.T) {
	r := &Run{}
	bashAsk := func(id, key string) agent.Ask {
		return agent.Ask{CallID: id, ToolName: "Bash", SessionRuleKey: key}
	}
	p := &interruptState{
		cards: []parkedCard{
			{ns: "ns-a", kind: "approvals", asks: []agent.Ask{bashAsk("c1", "bash:npm *")}},
			{ns: "ns-b", kind: "approvals", asks: []agent.Ask{bashAsk("c2", "bash:npm *")}},
			{ns: "ns-c", kind: "approvals", asks: []agent.Ask{bashAsk("c3", "bash:go *")}},
			{ns: "ns-d", kind: "ask", asks: []agent.Ask{{CallID: "c4", ToolName: "AskUserQuestion", Questions: []tools.Question{{}}}}},
		},
		reply: make(chan any, 1),
	}
	r.mu.Lock()
	r.pending = p
	r.mu.Unlock()
	body := []byte(`{"answers":[{"key":"ns-a","value":{"decisions":{"c1":{"outcome":"allow","grant":"session"}}}}]}`)
	if err := r.answer(body); err != nil {
		t.Fatal(err)
	}
	resume := <-p.reply
	m, ok := resume.(map[string]any)
	if !ok {
		t.Fatalf("resume = %#v, want the NS map", resume)
	}
	if len(m) != 2 {
		t.Fatalf("answered keys = %v, want ns-a + the collapsed ns-b only", m)
	}
	if _, ok := m["ns-b"]; !ok {
		t.Fatal("same-key sibling card not collapsed by the session grant")
	}
	ans, ok := m["ns-b"].(agent.ApprovalAnswer)
	if !ok || ans.Decisions["c2"].Outcome != agent.OutcomeAllow {
		t.Fatalf("collapsed card answer = %#v, want allow-once", m["ns-b"])
	}
	if _, ok := m["ns-c"]; ok {
		t.Fatal("different rule key must stay pending")
	}
	if _, ok := m["ns-d"]; ok {
		t.Fatal("ask card must stay pending")
	}
}

// Given an answer arriving in the resume window (no pending pause — the
// e2e composition bug: the UI optimistically keeps the sibling card
// answerable and the answer used to 400),
// When the interrupted child re-parks the same card,
// Then the buffered deny applies to that next park without anyone answering
// it, resuming with a scalar ApprovalAnswer.
func TestBufferedAnswerAppliesToNextPark(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}, ctx: t.Context()}
	ask := agent.Ask{CallID: "c2", ToolName: "Bash", SessionRuleKey: "bash:npm *"}
	ns := "subagent:general-x/approval:deadbeef"

	// The race window: no pending pause.
	body := []byte(`{"answers":[{"key":"` + ns + `","value":{"decisions":{"c2":{"outcome":"deny"}}}}]}`)
	if err := r.answer(body); err != nil {
		t.Fatalf("answer in the resume window must buffer, got: %v", err)
	}

	// The re-park arrives: the buffered deny applies without anyone
	// answering the new pause.
	done := make(chan any, 1)
	go func() {
		ans, err := r.handleInterrupt(context.Background(), []agent.PauseCard{{
			NS:    ns,
			Value: agent.ApprovalRequest{Asks: []agent.Ask{ask}},
		}})
		if err != nil {
			t.Error(err)
		}
		done <- ans
	}()
	select {
	case ans := <-done:
		// Single pending card answered by the buffer → scalar resume.
		got, ok := ans.(agent.ApprovalAnswer)
		if !ok || got.Decisions["c2"].Outcome != agent.OutcomeDeny {
			t.Fatalf("buffered answer did not apply: %#v", ans)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handleInterrupt blocked: the buffered answer never applied")
	}
}

// Given a buffered entry whose card never re-parks (the sibling completed
// instead),
// When the next park carries no matching card,
// Then the stale entry is discarded and the pause waits for a real answer.
func TestBufferedAnswerForVanishedCardIsDropped(t *testing.T) {
	r := &Run{id: "test", subs: map[*subscriber]struct{}{}, ctx: t.Context()}
	if err := r.answer([]byte(`{"answers":[{"key":"ghost/ns","value":{"approve":true}}]}`)); err != nil {
		t.Fatalf("buffer: %v", err)
	}
	// Park an unrelated card; the stale buffer entry must not leak into it.
	done := make(chan struct{})
	r.onPark = func() { close(done) }
	go func() {
		_, _ = r.handleInterrupt(context.Background(), []agent.PauseCard{{
			NS:    "other/ns",
			Value: agent.PermissionRequest{ToolName: "Bash"},
		}})
	}()
	<-done
	select {
	case ans := <-r.pending.reply:
		t.Fatalf("stale buffered entry leaked: %#v", ans)
	default:
	}
	r.cancelRun(StopReasonUser)
}

// Given cancel-semantics bug 4 — the stop cause is written exactly once, at
// cancelRun, the single write point — with the timer-vs-user race window
// forced deterministically by sequencing the two cancelRun calls in both
// orders (the stamp decision happens under the run mutex),
// When a late parked-TTL stamp or a late user cancel arrives,
// Then the first writer wins (no relabeling), and a run cancelled without
// an explicit cause falls back to user_stop for wire compatibility.
func TestStopCauseSingleWriteFirstWriterWins(t *testing.T) {
	newCancelled := func(id string) *Run {
		r := newRun(id, nil, t.Context(), func() {})
		r.finish(EventDone, map[string]any{"cancelled": true})
		return r
	}

	r := newCancelled("user-first")
	r.cancelRun(StopReasonUser)
	r.cancelRun(StopReasonParkedTTL) // late TTL timer: must not relabel
	if reason, cancelled := r.cancelledReason(); !cancelled || reason != StopReasonUser {
		t.Fatalf("cancelledReason = %q/%v, want user_stop/true (first writer wins)", reason, cancelled)
	}
	if got := r.stopCause(); got != StopReasonUser {
		t.Fatalf("stopCause = %q, want user_stop", got)
	}

	r2 := newCancelled("ttl-first")
	r2.cancelRun(StopReasonParkedTTL)
	r2.cancelRun(StopReasonUser) // late user cancel: must not relabel
	if reason, _ := r2.cancelledReason(); reason != StopReasonParkedTTL {
		t.Fatalf("cancelledReason = %q, want parked_ttl (first writer wins)", reason)
	}

	// A run cancelled without an explicit cause falls back to user_stop
	// (wire compatibility: the done payload and notice always carry a
	// reason, and pre-cause cancellations were all user stops).
	r3 := newCancelled("unstamped")
	if reason, _ := r3.cancelledReason(); reason != StopReasonUser {
		t.Fatalf("unstamped cancelledReason = %q, want user_stop fallback", reason)
	}
}
