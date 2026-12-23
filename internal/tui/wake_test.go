package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/messages"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
)

// Wake driver tests (see wake.go): the observer installed by New hands
// queued notifications to the Update loop, which wakes an idle session into
// a run over the coalesced queue. All tests drive Update directly and stay
// bounded — no tea.Program is run.

// Given a queued notification, When QueueNotification signals notifyCh,
// the Update loop wakes, and a clean runDone arrives, Then the signal
// carries the tagged item, the idle session starts a run over the
// coalesced queue with a banner, a second signal while running is a
// no-op, and the empty-queue finish returns the session to idle.
func TestWakeDrivesIdleNotificationIntoRun(t *testing.T) {
	a := newFakeAgent(t, messages.AI("noted"), messages.AI("noted again"))
	m := New(a, nil, config.Config{})

	// New installs the observer: the queued item also lands on notifyCh.
	a.QueueNotification("background-task-completed", "shell 1 done")
	var q agent.QueuedInput
	select {
	case q = <-m.notifyCh:
	case <-time.After(2 * time.Second):
		t.Fatal("observer did not deliver the queued notification to notifyCh")
	}
	if q.Tag != "background-task-completed" || q.Text != "shell 1 done" {
		t.Fatalf("signaled item = %+v", q)
	}

	// The signal wakes the idle session: the queue is drained into one
	// tagged Human turn and a run starts.
	mm, _ := m.Update(notificationQueued{item: q})
	m = mm.(*Model)
	if !m.running {
		t.Fatal("a queued notification must wake an idle session")
	}
	last := m.history[len(m.history)-1]
	if last.Role != messages.RoleHuman ||
		!strings.Contains(last.Content, "background-task-completed") ||
		!strings.Contains(last.Content, "shell 1 done") {
		t.Fatalf("wake turn = %+v, want the tagged notification", last)
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "⏵ background notification") {
		t.Fatalf("transcript missing the wake banner:\n%s", strings.Join(m.lines, "\n"))
	}

	// A signal while the wake run is in flight changes nothing: the running
	// turn's tool rounds deliver queued items in-turn.
	before := len(m.history)
	mm, _ = m.Update(notificationQueued{})
	m = mm.(*Model)
	if !m.running || len(m.history) != before {
		t.Fatalf("signal while running: running=%v history=%d (want %d)",
			m.running, len(m.history), before)
	}

	// A clean finish with an empty queue returns the session to idle.
	mm, _ = m.Update(runDone{result: m.history})
	m = mm.(*Model)
	if m.running {
		t.Fatal("runDone must clear running")
	}
}

// Given a notification landing mid-run after the last tool round, When
// the clean runDone re-checks the queue, Then the running turn is not
// disturbed and the leftover item wakes the session into a tagged turn
// instead of waiting for a user.
func TestWakeAfterRunDoneRecoversLateNotifications(t *testing.T) {
	a := newFakeAgent(t, messages.AI("one"), messages.AI("two"))
	m := New(a, nil, config.Config{})

	m.running = true // a user turn is in flight
	a.QueueNotification("background-task-completed", "shell 1 done")
	select {
	case q := <-m.notifyCh:
		mm, _ := m.Update(notificationQueued{item: q})
		m = mm.(*Model)
	case <-time.After(2 * time.Second):
		t.Fatal("observer did not deliver the queued notification to notifyCh")
	}
	if !m.running {
		t.Fatal("a signal while running must not disturb the run")
	}

	// The clean finish drains the leftover queue into a fresh wake run.
	mm, _ := m.Update(runDone{result: m.history})
	m = mm.(*Model)
	if !m.running {
		t.Fatal("runDone must wake the session on leftover notifications")
	}
	last := m.history[len(m.history)-1]
	if last.Role != messages.RoleHuman ||
		!strings.Contains(last.Content, "background-task-completed") ||
		!strings.Contains(last.Content, "shell 1 done") {
		t.Fatalf("wake turn = %+v, want the tagged notification", last)
	}
}

// Given a queued notification and an interrupted run, When the canceled
// runDone arrives, Then the session stays idle, the item stays queued for
// the next user turn, and no history is appended.
func TestWakeSkippedAfterInterruptedRun(t *testing.T) {
	a := newFakeAgent(t, messages.AI("ok"))
	m := New(a, nil, config.Config{})
	a.QueueNotification("background-task-completed", "shell 1 done")
	<-m.notifyCh // already buffered by the observer above

	m.running = true
	m.interrupting = true
	mm, _ := m.Update(runDone{err: context.Canceled})
	m = mm.(*Model)
	if m.running {
		t.Fatal("an interrupted run must leave the session idle")
	}
	if got := a.QueuedInputCountFor(""); got != 1 {
		t.Fatalf("queued items after interrupt = %d, want 1 (kept for the next user run)", got)
	}
	if len(m.history) != 0 {
		t.Fatalf("interrupted run appended history: %+v", m.history)
	}
}

// Given the armNotifications command parked on notifyCh, When a
// notification is queued the way the runtime would, Then the command
// yields it as a notificationQueued message.
func TestWakeArmNotificationsYieldsQueuedSignal(t *testing.T) {
	a := newFakeAgent(t)
	m := New(a, nil, config.Config{})
	cmd := m.armNotifications()
	if cmd == nil {
		t.Fatal("armNotifications must return a command")
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	a.QueueNotification("background-task-completed", "shell 2 done")
	select {
	case msg := <-done:
		nq, ok := msg.(notificationQueued)
		if !ok {
			t.Fatalf("armNotifications yielded %T, want notificationQueued", msg)
		}
		if nq.item.Tag != "background-task-completed" || nq.item.Text != "shell 2 done" {
			t.Fatalf("yielded item = %+v", nq.item)
		}
	case <-time.After(2 * time.Second):
		// Unblock the parked read so no goroutine outlives the test.
		a.QueueNotification("test-unblock", "x")
		t.Fatal("armNotifications did not yield the queued notification")
	}
}

// Given a Quiet item (a user stop) signaled to the Update loop, When the
// signal and a clean runDone re-check arrive, Then neither starts a run,
// the item stays queued for the next user turn, and no wakeable items
// remain.
func TestQuietNotificationDoesNotWakeIdleSession(t *testing.T) {
	a := newFakeAgent(t, messages.AI("ok"))
	m := New(a, nil, config.Config{})

	a.QueueQuietNotificationFor("", "background-task-completed",
		"Background shell 1 was killed by the user: npm run dev")
	select {
	case q := <-m.notifyCh:
		if !q.Quiet {
			t.Fatalf("signaled item = %+v, want Quiet", q)
		}
		mm, _ := m.Update(notificationQueued{item: q})
		m = mm.(*Model)
	case <-time.After(2 * time.Second):
		t.Fatal("observer did not deliver the quiet notification to notifyCh")
	}
	if m.running {
		t.Fatal("a quiet notification must not wake an idle session")
	}
	if got := a.QueuedInputCountFor(""); got != 1 {
		t.Fatalf("queued items = %d, want 1 (kept for the next user run)", got)
	}
	if got := a.WakeableCountFor(""); got != 0 {
		t.Fatalf("wakeable items = %d, want 0", got)
	}

	// The clean-finish re-check wakes on leftover wake-worthy items only.
	mm, _ := m.Update(runDone{result: m.history})
	m = mm.(*Model)
	if m.running {
		t.Fatal("runDone must not wake the session on a quiet-only queue")
	}
	if got := a.QueuedInputCountFor(""); got != 1 {
		t.Fatalf("queued items after runDone = %d, want 1", got)
	}
}
