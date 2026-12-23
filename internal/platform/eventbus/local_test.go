package eventbus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// publishN publishes n delta events and returns the assigned seqs.
func publishN(t *testing.T, b Bus, topic string, n int) []int64 {
	t.Helper()
	seqs := make([]int64, 0, n)
	for i := range n {
		seq, err := b.Publish(t.Context(), topic, Event{Type: "delta", Data: fmt.Sprintf("e%d", i)})
		if err != nil {
			t.Fatalf("Publish(%q) error: %v", topic, err)
		}
		seqs = append(seqs, seq)
	}
	return seqs
}

// recv returns the next event or fails the test after a timeout.
func recv(t *testing.T, sub *Subscription) Event {
	t.Helper()
	select {
	case ev, ok := <-sub.C():
		if !ok {
			t.Fatal("subscription channel closed unexpectedly")
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

// expectNoEvent fails the test if an event arrives within a short window.
func expectNoEvent(t *testing.T, sub *Subscription) {
	t.Helper()
	select {
	case ev := <-sub.C():
		t.Fatalf("unexpected event: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

// Given a local bus, When events are published with a caller-supplied Seq
// (which must be ignored), Then Publish assigns 1, 2, 3 per topic and a
// later subscriber replays exactly those sequences.
func TestPublishAssignsMonotonicSeq(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	// Publish must ignore the caller-supplied Seq.
	seqs := make([]int64, 0, 3)
	for range 3 {
		seq, err := bus.Publish(t.Context(), "run-1", Event{Type: "delta", Seq: 99})
		if err != nil {
			t.Fatalf("Publish error: %v", err)
		}
		seqs = append(seqs, seq)
	}
	for i, want := range []int64{1, 2, 3} {
		if seqs[i] != want {
			t.Fatalf("seqs = %v, want [1 2 3]", seqs)
		}
	}

	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()
	for want := int64(1); want <= 3; want++ {
		if ev := recv(t, sub); ev.Seq != want {
			t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
		}
	}
}

// Given two topics published on one bus, When each is read, Then each
// topic numbers its own sequence from 1 and topic b's events never leak
// into a topic a subscription.
func TestTopicsAreIsolated(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	seqsA := publishN(t, bus, "a", 2)
	seqsB := publishN(t, bus, "b", 3)
	if seqsA[0] != 1 || seqsA[1] != 2 {
		t.Fatalf("topic a seqs = %v, want [1 2]", seqsA)
	}
	if seqsB[0] != 1 || seqsB[1] != 2 || seqsB[2] != 3 {
		t.Fatalf("topic b seqs = %v, want [1 2 3]", seqsB)
	}

	subA, err := bus.Subscribe(t.Context(), "a", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer subA.Unsubscribe()
	for i := range 2 {
		ev := recv(t, subA)
		if ev.Data != fmt.Sprintf("e%d", i) {
			t.Fatalf("topic a event %d data = %v, want e%d", i, ev.Data, i)
		}
	}
	expectNoEvent(t, subA) // topic b events must not leak into a
}

// Given four published events, When Subscribe is called with sinceSeq 0,
// a mid value, the head, or beyond the head, Then the replay covers the
// full history, the tail, or nothing respectively.
func TestSubscribeReplaysHistory(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()
	publishN(t, bus, "run-1", 4)

	tests := []struct {
		name     string
		sinceSeq int64
		wantSeqs []int64
	}{
		{"zero replays full history", 0, []int64{1, 2, 3, 4}},
		{"mid value replays tail", 2, []int64{3, 4}},
		{"at head replays nothing", 4, nil},
		{"beyond head replays nothing", 10, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sub, err := bus.Subscribe(t.Context(), "run-1", tt.sinceSeq)
			if err != nil {
				t.Fatalf("Subscribe error: %v", err)
			}
			defer sub.Unsubscribe()
			for _, want := range tt.wantSeqs {
				if ev := recv(t, sub); ev.Seq != want {
					t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
				}
			}
			expectNoEvent(t, sub)
		})
	}
}

// Given a subscriber present before any publish, When events are
// published, Then the subscriber receives each one live with its assigned
// sequence.
func TestSubscribeReceivesLiveEvents(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()

	seqs := publishN(t, bus, "run-1", 2)
	for i, want := range seqs {
		ev := recv(t, sub)
		if ev.Seq != want || ev.Type != "delta" {
			t.Fatalf("live event %d = %+v, want seq %d type delta", i, ev, want)
		}
	}
}

// Given three already-published events, When Subscribe runs with a
// negative sinceSeq (live-only), Then no history is replayed.
func TestSubscribeLiveOnlySkipsHistory(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()
	publishN(t, bus, "run-1", 3)

	// sinceSeq < 0 subscribes live-only: no history is replayed.
	sub, err := bus.Subscribe(t.Context(), "run-1", -1)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()
	expectNoEvent(t, sub)
}

// Given a live-only subscription over a topic with existing history, When
// new events are published, Then only the new events are delivered and
// nothing else arrives afterwards.
func TestSubscribeLiveOnlyReceivesNewEvents(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()
	publishN(t, bus, "run-1", 2)

	sub, err := bus.Subscribe(t.Context(), "run-1", -1)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()

	seqs := publishN(t, bus, "run-1", 2)
	for i, want := range seqs {
		if ev := recv(t, sub); ev.Seq != want {
			t.Fatalf("live event %d seq = %d, want %d", i, ev.Seq, want)
		}
	}
	expectNoEvent(t, sub)
}

// Given a bus with a retention cap of 3 and five published events, When a
// new subscriber replays from 0, Then only the newest three (seqs 3-5)
// survive and nothing more arrives.
func TestRetentionTruncatesHistory(t *testing.T) {
	bus := NewLocalWithRetention(3)
	defer bus.Close()
	publishN(t, bus, "run-1", 5)

	// Only the newest 3 events survive the retention cap.
	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()
	for _, want := range []int64{3, 4, 5} {
		if ev := recv(t, sub); ev.Seq != want {
			t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
		}
	}
	expectNoEvent(t, sub)
}

// Given a retention cap of 3, When exactly 3 or 4 events are published,
// Then the full history replays at N and the oldest event is dropped at
// N+1 (seqs 2-4 replay).
func TestRetentionBoundary(t *testing.T) {
	tests := []struct {
		name     string
		publish  int
		wantSeqs []int64
	}{
		{"exactly N retained in full", 3, []int64{1, 2, 3}},
		{"N+1 drops the oldest", 4, []int64{2, 3, 4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bus := NewLocalWithRetention(3)
			defer bus.Close()
			publishN(t, bus, "run-1", tt.publish)

			sub, err := bus.Subscribe(t.Context(), "run-1", 0)
			if err != nil {
				t.Fatalf("Subscribe error: %v", err)
			}
			defer sub.Unsubscribe()
			for _, want := range tt.wantSeqs {
				if ev := recv(t, sub); ev.Seq != want {
					t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
				}
			}
			expectNoEvent(t, sub)
		})
	}
}

// Given NewLocal, a zero retention cap, and a negative cap, When ten
// events are published and replayed from 0, Then full history survives in
// all three configurations (unbounded by default).
func TestRetentionUnboundedByDefault(t *testing.T) {
	// NewLocal and a non-positive retention cap keep full history.
	for name, bus := range map[string]*Local{
		"NewLocal":       NewLocal(),
		"zero retention": NewLocalWithRetention(0),
		"negative cap":   NewLocalWithRetention(-5),
	} {
		t.Run(name, func(t *testing.T) {
			defer bus.Close()
			publishN(t, bus, "run-1", 10)

			sub, err := bus.Subscribe(t.Context(), "run-1", 0)
			if err != nil {
				t.Fatalf("Subscribe error: %v", err)
			}
			defer sub.Unsubscribe()
			for want := int64(1); want <= 10; want++ {
				if ev := recv(t, sub); ev.Seq != want {
					t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
				}
			}
		})
	}
}

// Given an active subscription that has drained its replay, When
// Unsubscribe runs, Then the channel closes; further publishes neither
// deliver nor panic, a second Unsubscribe is an idempotent no-op.
func TestUnsubscribe(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	publishN(t, bus, "run-1", 1)
	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	recv(t, sub) // drain replay

	sub.Unsubscribe()
	if _, ok := <-sub.C(); ok {
		t.Fatal("channel should be closed after Unsubscribe")
	}

	publishN(t, bus, "run-1", 3) // must not panic or deliver
	if _, ok := <-sub.C(); ok {
		t.Fatal("channel should stay closed after further publishes")
	}

	sub.Unsubscribe() // idempotent, must not panic
}

// Given a subscriber that never drains its buffer, When
// defaultBuffer+36 events are published, Then Publish completes without
// blocking, the subscriber keeps only the first defaultBuffer events (the
// rest are dropped; clients recover via sinceSeq replay), and a fresh
// subscriber can still replay everything from history.
func TestSlowSubscriberDropsWithoutBlockingPublish(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	// Empty history at subscribe time: buffer is exactly defaultBuffer.
	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer sub.Unsubscribe()

	const total = defaultBuffer + 36
	done := make(chan struct{})
	go func() {
		defer close(done)
		publishN(t, bus, "run-1", total)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked on a slow subscriber")
	}

	// Only the first defaultBuffer events fit; the rest are dropped. The
	// client is expected to recover the gap via a sinceSeq replay.
	for want := int64(1); want <= defaultBuffer; want++ {
		if ev := recv(t, sub); ev.Seq != want {
			t.Fatalf("delivered seq = %d, want %d", ev.Seq, want)
		}
	}
	expectNoEvent(t, sub)

	// A fresh subscriber can replay everything, including the dropped tail.
	replay, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer replay.Unsubscribe()
	for want := int64(1); want <= total; want++ {
		if ev := recv(t, replay); ev.Seq != want {
			t.Fatalf("replayed seq = %d, want %d", ev.Seq, want)
		}
	}
}

// Given a bus with an active subscription, When Close runs, Then the
// subscription channel closes, later Publish and Subscribe fail with
// ErrClosed, a second Close is a no-op, and Unsubscribe after Close does
// not panic.
func TestClose(t *testing.T) {
	bus := NewLocal()
	publishN(t, bus, "run-1", 1)
	sub, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	recv(t, sub) // drain replay

	if err := bus.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if _, ok := <-sub.C(); ok {
		t.Fatal("active subscription channel should be closed on Close")
	}

	if _, err := bus.Publish(t.Context(), "run-1", Event{Type: "delta"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Publish after Close = %v, want ErrClosed", err)
	}
	if _, err := bus.Subscribe(t.Context(), "run-1", 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("Subscribe after Close = %v, want ErrClosed", err)
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}

	sub.Unsubscribe() // after Close: no-op, must not panic
}

// Given a canceled context, When Publish or Subscribe is called with it,
// Then each fails with context.Canceled.
func TestCanceledContext(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := bus.Publish(ctx, "run-1", Event{Type: "delta"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Publish with canceled ctx = %v, want context.Canceled", err)
	}
	if _, err := bus.Subscribe(ctx, "run-1", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("Subscribe with canceled ctx = %v, want context.Canceled", err)
	}
}

// Given 8 concurrent publishers of 50 events each plus subscribe/
// unsubscribe churn and a draining reader, When they all run against one
// bus, Then the assigned sequences form an exact 1..400 permutation (no
// lost, duplicated, or reordered assignments).
func TestConcurrentPublishSubscribe(t *testing.T) {
	bus := NewLocal()
	defer bus.Close()

	const (
		publishers       = 8
		eventsPerPub     = 50
		subscriberChurns = 16
	)

	// One long-lived reader keeps draining so the race detector sees real
	// fanout traffic.
	reader, err := bus.Subscribe(t.Context(), "run-1", 0)
	if err != nil {
		t.Fatalf("Subscribe error: %v", err)
	}
	defer reader.Unsubscribe()
	stop := make(chan struct{})
	var readerWG sync.WaitGroup
	readerWG.Go(func() {
		for {
			select {
			case _, ok := <-reader.C():
				if !ok {
					return
				}
			case <-stop:
				return
			}
		}
	})

	seqCh := make(chan int64, publishers*eventsPerPub)
	var wg sync.WaitGroup
	for p := range publishers {
		wg.Go(func() {
			for range eventsPerPub {
				seq, err := bus.Publish(t.Context(), "run-1", Event{Type: "delta", Data: p})
				if err != nil {
					t.Errorf("Publish error: %v", err)
					return
				}
				seqCh <- seq
			}
		})
	}
	// Concurrent subscribe/unsubscribe churn.
	for range subscriberChurns {
		wg.Go(func() {
			sub, err := bus.Subscribe(t.Context(), "run-1", 0)
			if err != nil {
				t.Errorf("Subscribe error: %v", err)
				return
			}
			sub.Unsubscribe()
		})
	}
	wg.Wait()
	close(stop)
	readerWG.Wait()

	seqs := make([]int64, 0, publishers*eventsPerPub)
	for range publishers * eventsPerPub {
		seqs = append(seqs, <-seqCh)
	}
	slices.Sort(seqs)
	for i, seq := range seqs {
		if seq != int64(i)+1 {
			t.Fatalf("seqs not a 1..%d permutation: got %d at index %d", publishers*eventsPerPub, seq, i)
		}
	}
}
