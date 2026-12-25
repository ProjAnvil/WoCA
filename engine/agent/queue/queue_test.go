package queue

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/tracing"
)

// The buffer-mechanics tests in this file moved from internal/agent
// (queue_test.go and the addTagged atomicity pin in activity_test.go) when
// the queue was extracted (queue-extract spec): the semantics are the
// buffer's own, so the pins live with the code. Identifier names adapted to
// the package's own (Buffer.Add/AddTagged/Drain/Count for the former
// queue.add/addTagged/drain/count); the cases and expectations are
// unchanged. The agent-side wiring tests (run-start prepend, toolsNode
// attach, observer, released interplay) stayed in internal/agent.

// TestAddDrainCount: given a buffer fed two valid and one whitespace-only
// input (moved from internal/agent/queue_test.go as TestQueueDrainSemantics),
// When Count and Drain are called,
// Then Add dropped the whitespace-only text, Count mirrors the buffered
// total, and Drain returns items in arrival order and clears.
func TestAddDrainCount(t *testing.T) {
	b := &Buffer{}
	b.Add("first")
	b.Add("  ") // whitespace-only: ignored
	b.Add("second")
	if got := b.Count(""); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
	items := b.Drain("")
	if len(items) != 2 || items[0].Text != "first" || items[1].Text != "second" {
		t.Fatalf("drain = %+v", items)
	}
	if got := b.Count(""); got != 0 {
		t.Fatalf("buffer not cleared: %d", got)
	}
	if again := b.Drain(""); len(again) != 0 {
		t.Fatalf("second drain = %+v", again)
	}
}

// TestAddConcurrent: given 32 goroutines Adding to one buffer concurrently
// (moved from internal/agent/queue_test.go as TestQueueInputConcurrent),
// When they all finish,
// Then concurrent Add is safe and loses nothing — Count reports 32.
func TestAddConcurrent(t *testing.T) {
	b := &Buffer{}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			b.Add(strings.Repeat("x", i+1))
		})
	}
	wg.Wait()
	if got := b.Count(""); got != 32 {
		t.Fatalf("count = %d, want 32", got)
	}
}

// TestSessionDrainSemantics: given a buffer holding unscoped, session-a,
// and session-b items (moved from internal/agent/queue_test.go as
// TestQueueSessionDrainSemantics),
// When per-session counts are read and the buffer is drained for "a" and
// then unscoped,
// Then draining for session "a" returns the unscoped items plus "a"'s own
// and leaves other sessions' items buffered, the count for a session mirrors
// what a run in that session would drain, and the unscoped drain takes
// everything left across sessions.
func TestSessionDrainSemantics(t *testing.T) {
	b := &Buffer{}
	b.Add("unscoped")                                                        // Session ""
	b.AddTagged(nil, QueuedInput{Text: "for-a", Tag: "tag-a", Session: "a"}) // Session "a"
	b.AddTagged(nil, QueuedInput{Text: "for-b", Tag: "tag-b", Session: "b"}) // Session "b"

	if got := b.Count(""); got != 3 {
		t.Fatalf("unscoped count = %d, want 3 (counts every session)", got)
	}
	if got := b.Count("a"); got != 2 {
		t.Fatalf("count for a = %d, want 2 (unscoped + a)", got)
	}
	if got := b.Count("b"); got != 2 {
		t.Fatalf("count for b = %d, want 2 (unscoped + b)", got)
	}

	items := b.Drain("a")
	if len(items) != 2 ||
		items[0].Text != "unscoped" || items[0].Session != "" ||
		items[1].Text != "for-a" || items[1].Session != "a" {
		t.Fatalf("drain for a = %+v", items)
	}
	if got := b.Count("a"); got != 0 {
		t.Fatalf("after drain for a: count for a = %d, want 0", got)
	}
	if got := b.Count(""); got != 1 {
		t.Fatalf("after drain for a: total = %d, want 1 (b still buffered)", got)
	}

	// The unscoped drain takes everything that is left, across sessions.
	rest := b.Drain("")
	if len(rest) != 1 || rest[0].Text != "for-b" || rest[0].Session != "b" {
		t.Fatalf("unscoped drain = %+v", rest)
	}
}

// TestDrainUnscopedReturnsEverything: given a buffer with items from
// multiple sessions (moved from internal/agent/queue_test.go as
// TestQueueDrainUnscopedReturnsEverything),
// When drain("") is called — an unscoped run such as the TUI —
// Then it takes every buffered item regardless of session and the buffer
// empties.
func TestDrainUnscopedReturnsEverything(t *testing.T) {
	b := &Buffer{}
	b.Add("unscoped")
	b.AddTagged(nil, QueuedInput{Text: "for-a", Tag: "tag-a", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "for-b", Tag: "tag-b", Session: "b"})

	items := b.Drain("")
	if len(items) != 3 {
		t.Fatalf("drain(\"\") = %+v, want all 3 items", items)
	}
	if got := b.Count(""); got != 0 {
		t.Fatalf("buffer not cleared: %d", got)
	}
}

// TestAddTaggedRejectsReleasedUnderLock: given a released predicate consulted
// INSIDE the buffer's critical section (moved from internal/agent/
// activity_test.go; the genuinely concurrent interleaving stays in
// internal/agent as TestReleasedDropAtomicWithQueueing),
// When both serial orderings around a mark+drop run — an item appended
// before the mark followed by DropScope, and an append attempted after the
// mark —
// Then nothing is left behind (the primitive's atomicity contract, round-1
// review fix): the pre-mark item is removed by the drop, post-mark appends
// are refused outright, blank text still drops, and unscoped items never
// consult the predicate.
func TestAddTaggedRejectsReleasedUnderLock(t *testing.T) {
	b := &Buffer{}
	marked := false
	reject := func(string) bool { return marked }

	// Ordering 1: append lands before the mark; DropScope then removes it.
	if !b.AddTagged(reject, QueuedInput{Text: "a", Tag: "t", Session: "s"}) {
		t.Fatal("pre-mark item refused")
	}
	marked = true
	if dropped := b.DropScope("s"); dropped != 1 {
		t.Fatalf("DropScope removed %d, want 1", dropped)
	}
	if n := b.Count("s"); n != 0 {
		t.Fatalf("%d items survived DropScope", n)
	}

	// Ordering 2: append attempts after the mark are refused under the lock.
	if b.AddTagged(reject, QueuedInput{Text: "b", Tag: "t", Session: "s"}) {
		t.Fatal("item queued for a released session")
	}
	if n := b.Count("s"); n != 0 {
		t.Fatalf("released session holds %d items", n)
	}
	// Blank text is still dropped, predicate or not.
	if b.AddTagged(reject, QueuedInput{Text: "  ", Tag: "t", Session: "s"}) {
		t.Fatal("blank text queued")
	}
	// Unscoped items never consult the predicate.
	if !b.AddTagged(reject, QueuedInput{Text: "u", Tag: "t"}) {
		t.Fatal("unscoped item refused")
	}
}

// TestWakeableCountExcludesQuiet: given a session holding one loud item and
// one Quiet item plus an unscoped item (the D1 half of the count surface),
// When WakeableCount and Count are read per session,
// Then WakeableCount counts only the non-Quiet items a run in session would
// drain, while Count still sees Quiet items — they are delivered, they just
// never trigger a run.
func TestWakeableCountExcludesQuiet(t *testing.T) {
	b := &Buffer{}
	b.AddTagged(nil, QueuedInput{Text: "loud", Tag: "t", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "hush", Tag: "t", Session: "a", Quiet: true})
	b.Add("typed") // unscoped, never Quiet
	if got := b.WakeableCount("a"); got != 2 {
		t.Fatalf("wakeable for a = %d, want 2 (loud + typed, Quiet excluded)", got)
	}
	if got := b.Count("a"); got != 3 {
		t.Fatalf("count for a = %d, want 3 (Quiet still delivered)", got)
	}
	if got := b.WakeableCount("b"); got != 1 {
		t.Fatalf("wakeable for b = %d, want 1 (unscoped only)", got)
	}
}

// TestTaggedCountCountsTaggedOnly: given tagged (loud and Quiet), untagged,
// and unscoped items in a session,
// When TaggedCount — the pending-notification count the activity seam
// surfaces report — is read,
// Then it counts tagged items only, Quiet included, session visibility
// applied.
func TestTaggedCountCountsTaggedOnly(t *testing.T) {
	b := &Buffer{}
	b.AddTagged(nil, QueuedInput{Text: "notif", Tag: "bg", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "quiet notif", Tag: "bg", Session: "a", Quiet: true})
	b.AddTagged(nil, QueuedInput{Text: "steer", Session: "a"}) // untagged steer
	b.Add("typed")
	if got := b.TaggedCount("a"); got != 2 {
		t.Fatalf("tagged for a = %d, want 2 (Quiet included, untagged excluded)", got)
	}
	if got := b.TaggedCount("b"); got != 0 {
		t.Fatalf("tagged for b = %d, want 0", got)
	}
}

// TestFormatAndCoalesce: given queued inputs with the default tag, a custom
// tag, and a nil slice,
// When Format and Coalesce render them,
// Then the rendering is pinned byte-for-byte: the default queued-user-input
// wrapper with trimmed text, custom tags passed through, Coalesce joining
// each item's block with a blank line, and empty input yielding an empty
// Human message.
func TestFormatAndCoalesce(t *testing.T) {
	got := Format(QueuedInput{Text: "  hello \n"})
	if got.Role != messages.RoleHuman || got.Content != "<queued-user-input>\nhello\n</queued-user-input>" {
		t.Fatalf("Format default tag = %+v", got)
	}
	got = Format(QueuedInput{Text: "done", Tag: "background-task-completed"})
	if got.Content != "<background-task-completed>\ndone\n</background-task-completed>" {
		t.Fatalf("Format custom tag = %+v", got)
	}

	coalesced := Coalesce([]QueuedInput{
		{Text: "one", Session: "a"},
		{Text: "two", Tag: "bg", Session: "a"},
	})
	want := "<queued-user-input>\none\n</queued-user-input>\n\n<bg>\ntwo\n</bg>"
	if coalesced.Role != messages.RoleHuman || coalesced.Content != want {
		t.Fatalf("Coalesce = %q, want %q", coalesced.Content, want)
	}
	if empty := Coalesce(nil); empty.Content != "" || empty.Role != messages.RoleHuman {
		t.Fatalf("Coalesce(nil) = %+v, want empty human message", empty)
	}
}

// TestSessionFrom: given a bare context and a run-scoped context,
// When SessionFrom reads each,
// Then the run-scoped ctx yields its session id and the bare ctx yields ""
// (unscoped delivery — the TUI/REPL case).
func TestSessionFrom(t *testing.T) {
	if got := SessionFrom(t.Context()); got != "" {
		t.Fatalf("SessionFrom(bare ctx) = %q, want \"\"", got)
	}
	ctx := tracing.WithRun(t.Context(), "run-1", "sess-1")
	if got := SessionFrom(ctx); got != "sess-1" {
		t.Fatalf("SessionFrom(run ctx) = %q, want sess-1", got)
	}
}

// TestInsertAssignsStableUniqueIDs: given a buffer fed through both insert
// paths (Add and AddTagged — the only ones),
// When the items are drained in arrival order,
// Then every item carries a non-zero ID, the IDs strictly increase with
// arrival, both paths draw from the same counter, and nothing was stamped
// with the caller's zero value.
func TestInsertAssignsStableUniqueIDs(t *testing.T) {
	b := &Buffer{}
	b.Add("first")
	b.AddTagged(nil, QueuedInput{Text: "second", Tag: "t", Session: "s"})
	b.Add("third")

	items := b.Drain("")
	if len(items) != 3 {
		t.Fatalf("drain = %+v, want 3 items", items)
	}
	last := uint64(0)
	for _, it := range items {
		if it.ID == 0 {
			t.Fatalf("item %q kept the zero ID", it.Text)
		}
		if it.ID <= last {
			t.Fatalf("IDs must increase with arrival: %d after %d", it.ID, last)
		}
		last = it.ID
	}
}

// TestConcurrentInsertAssignsUniqueIDs: given 32 goroutines inserting into
// one buffer concurrently,
// When they all finish and the buffer is listed,
// Then every one of the 32 items carries a distinct non-zero ID — the
// counter advances under the same lock as the append, so concurrent
// producers can never share one.
func TestConcurrentInsertAssignsUniqueIDs(t *testing.T) {
	b := &Buffer{}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			b.AddTagged(nil, QueuedInput{Text: strings.Repeat("x", i+1)})
		})
	}
	wg.Wait()

	seen := make(map[uint64]bool)
	for _, it := range b.List("") {
		if it.ID == 0 || seen[it.ID] {
			t.Fatalf("IDs must be unique and non-zero: id=%d again=%v", it.ID, seen[it.ID])
		}
		seen[it.ID] = true
	}
	if len(seen) != 32 {
		t.Fatalf("distinct IDs = %d, want 32", len(seen))
	}
}

// TestListSnapshotsTheVisibleItems: given a buffer holding unscoped,
// session-a and session-b items,
// When List is read per session,
// Then each session sees exactly what its drain would take, in buffer
// order; the snapshot is a copy (mutating it never reaches the buffer);
// List drains nothing; and a session with nothing visible gets an empty,
// non-nil slice.
func TestListSnapshotsTheVisibleItems(t *testing.T) {
	b := &Buffer{}
	b.Add("unscoped")
	b.AddTagged(nil, QueuedInput{Text: "for-a", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "for-b", Session: "b"})

	if got := b.List("a"); len(got) != 2 || got[0].Text != "unscoped" || got[1].Text != "for-a" {
		t.Fatalf("list for a = %+v, want unscoped + for-a in order", got)
	}
	if got := b.List(""); len(got) != 3 || got[2].Text != "for-b" {
		t.Fatalf("unscoped list = %+v, want the whole buffer in order", got)
	}
	// Session c sees the unscoped item (any run may deliver it) but neither
	// scoped one.
	if got := b.List("c"); len(got) != 1 || got[0].Text != "unscoped" {
		t.Fatalf("list for c = %+v, want only the unscoped item", got)
	}
	// A buffer with nothing visible for the session yields an empty,
	// non-nil slice.
	scopedOnly := &Buffer{}
	scopedOnly.AddTagged(nil, QueuedInput{Text: "for-a", Session: "a"})
	if got := scopedOnly.List("c"); got == nil || len(got) != 0 {
		t.Fatalf("list for c = %+v, want an empty non-nil slice", got)
	}

	// The snapshot is a copy: mutating it never reaches the buffer.
	items := b.List("a")
	items[0].Text = "mutated"
	if got := b.List("a"); got[0].Text != "unscoped" {
		t.Fatalf("mutation reached the buffer: %+v", got)
	}

	// List never drains.
	if got := b.Count(""); got != 3 {
		t.Fatalf("count after list = %d, want 3 (list must not drain)", got)
	}
}

// TestRemoveDeletesOneVisibleItemByID: given a buffer with unscoped,
// session-a and session-b items,
// When Remove runs for a's own id, session b's id THROUGH session a, and an
// unknown id,
// Then a's own removal takes exactly that item and leaves the rest in order,
// b's id is invisible to a (false, nothing removed — indistinguishable from
// an unknown id), and the drain afterwards agrees with what is left.
func TestRemoveDeletesOneVisibleItemByID(t *testing.T) {
	b := &Buffer{}
	b.Add("unscoped")
	b.AddTagged(nil, QueuedInput{Text: "for-a", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "for-b", Session: "b"})
	idA := b.List("a")[1].ID // for-a
	idB := b.List("b")[1].ID // for-b

	if !b.Remove("a", idA) {
		t.Fatal("removing a's own item reported false")
	}
	if got := b.List("a"); len(got) != 1 || got[0].Text != "unscoped" {
		t.Fatalf("list for a after remove = %+v, want only the unscoped item", got)
	}

	// b's item through session a: invisible, so false like an unknown id.
	if b.Remove("a", idB) {
		t.Fatal("removing b's item through session a reported true")
	}
	if b.Remove("a", idA+1000) { // an id nothing holds
		t.Fatal("removing an unknown id reported true")
	}
	if got := b.List("b"); len(got) != 2 || got[1].Text != "for-b" {
		t.Fatalf("b's item must survive a's removals: %+v", got)
	}

	// The drain agrees: unscoped plus b's own, in order.
	rest := b.Drain("")
	if len(rest) != 2 || rest[0].Text != "unscoped" || rest[1].Text != "for-b" {
		t.Fatalf("drain after removes = %+v", rest)
	}
}

// TestReorderReordersTheVisibleSet: given a buffer where session-a items and
// a session-b item are interleaved,
// When a's visible ids are reordered (middle, last, first) through the
// buffer,
// Then a's next drain returns exactly that order while the b item stays
// anchored in place (untouched — visible items never move a foreign one),
// and b's drain still returns only its own item.
func TestReorderReordersTheVisibleSet(t *testing.T) {
	b := &Buffer{}
	b.AddTagged(nil, QueuedInput{Text: "b-first", Session: "b"})
	b.AddTagged(nil, QueuedInput{Text: "a-one", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "a-two", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "a-three", Session: "a"})
	ids := b.List("a") // unscoped none; a's three in order
	if len(ids) != 3 || ids[0].Text != "a-one" || ids[1].Text != "a-two" || ids[2].Text != "a-three" {
		t.Fatalf("baseline list = %+v", ids)
	}

	if err := b.Reorder("a", []uint64{ids[1].ID, ids[2].ID, ids[0].ID}); err != nil {
		t.Fatalf("reorder: %v", err)
	}
	got := b.Drain("a")
	if len(got) != 3 || got[0].Text != "a-two" || got[1].Text != "a-three" || got[2].Text != "a-one" {
		t.Fatalf("drain for a after reorder = %+v, want two, three, one", got)
	}
	// The b item was an anchor: still queued for its own session, alone.
	if rest := b.Drain("b"); len(rest) != 1 || rest[0].Text != "b-first" {
		t.Fatalf("b's item must have stayed anchored: %+v", rest)
	}
}

// TestReorderUnscopedReordersEverything: given a buffer whose items carry
// mixed session scopes,
// When the unscoped "" reorders every id in a new order,
// Then the whole buffer takes that order — "" sees everything, so the next
// unscoped drain (the TUI/REPL case) returns the requested order.
func TestReorderUnscopedReordersEverything(t *testing.T) {
	b := &Buffer{}
	b.Add("one")
	b.AddTagged(nil, QueuedInput{Text: "two", Session: "s"})
	b.Add("three")
	all := b.List("")
	if err := b.Reorder("", []uint64{all[2].ID, all[0].ID, all[1].ID}); err != nil {
		t.Fatalf("reorder: %v", err)
	}
	got := b.Drain("")
	if len(got) != 3 || got[0].Text != "three" || got[1].Text != "one" || got[2].Text != "two" {
		t.Fatalf("unscoped drain after reorder = %+v, want three, one, two", got)
	}
}

// TestReorderMismatchAnswersErrQueueChanged: given a session with two
// visible items,
// When Reorder is called with a stale set (an id drained away), a stranger
// id, a duplicate, a subset, ids including another session's item, or an
// empty set over the non-empty visible one,
// Then every mismatch answers ErrQueueChanged with the buffer untouched (a
// mismatch never rearranges anything), while the empty set over an empty
// visible set succeeds as a no-op.
func TestReorderMismatchAnswersErrQueueChanged(t *testing.T) {
	b := &Buffer{}
	b.AddTagged(nil, QueuedInput{Text: "a-one", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "a-two", Session: "a"})
	b.AddTagged(nil, QueuedInput{Text: "b-one", Session: "b"})
	id1, id2 := b.List("a")[0].ID, b.List("a")[1].ID
	idB := b.List("b")[0].ID

	// An empty visible set takes the empty set fine: a successful no-op.
	if err := b.Reorder("c", nil); err != nil {
		t.Fatalf("empty set over empty visible = %v, want nil", err)
	}

	cases := []struct {
		name string
		ids  []uint64
	}{
		{"stale id drained away", []uint64{id1 + 1000, id2}},
		{"stranger id mixed in", []uint64{id1, id2, idB + 1000}},
		{"duplicate id", []uint64{id1, id1, id2}},
		{"subset of the visible set", []uint64{id1}},
		{"foreign session's id", []uint64{id1, id2, idB}},
		{"empty set over a visible set", nil},
	}
	for _, tc := range cases {
		if err := b.Reorder("a", tc.ids); !errors.Is(err, ErrQueueChanged) {
			t.Errorf("%s: reorder = %v, want ErrQueueChanged", tc.name, err)
		}
		// A mismatch never rearranges anything.
		if got := b.List("a"); len(got) != 2 || got[0].ID != id1 || got[1].ID != id2 {
			t.Errorf("%s: mismatch reordered the buffer: %+v", tc.name, got)
		}
	}
}

// Given a buffer under concurrent add/drain/reorder pressure from many
// goroutines,
// When the adders finish and the leftovers are drained,
// Then nothing is lost or duplicated — every added text appears exactly
// once across the drained outputs and the leftovers — and every raced
// reorder answered nil or ErrQueueChanged, never a third error.
func TestConcurrentAddDrainReorderPreservesContents(t *testing.T) {
	const (
		adders   = 8
		perAdd   = 50
		reorders = 2
	)
	b := &Buffer{}
	added := make(map[string]bool)
	for i := range adders {
		for j := range perAdd {
			added[fmt.Sprintf("t%d-%d", i, j)] = true
		}
	}

	var addWG sync.WaitGroup
	addWG.Add(adders)
	for i := range adders {
		go func() {
			defer addWG.Done()
			for j := range perAdd {
				b.Add(fmt.Sprintf("t%d-%d", i, j))
			}
		}()
	}
	addDone := make(chan struct{})
	go func() { addWG.Wait(); close(addDone) }()

	stopReorder := make(chan struct{})
	var reorderWG sync.WaitGroup
	reorderWG.Add(reorders)
	for range reorders {
		go func() {
			defer reorderWG.Done()
			for {
				select {
				case <-stopReorder:
					return
				default:
				}
				var ids []uint64
				for _, it := range b.List("s") {
					ids = append(ids, it.ID)
				}
				// Reverse: a deterministic shuffle that keeps the set exact.
				for l, r := 0, len(ids)-1; l < r; l, r = l+1, r-1 {
					ids[l], ids[r] = ids[r], ids[l]
				}
				if err := b.Reorder("s", ids); err != nil && !errors.Is(err, ErrQueueChanged) {
					t.Errorf("concurrent reorder = %v, want nil or ErrQueueChanged", err)
					return
				}
			}
		}()
	}

	// Drain concurrently until the adders are done and the buffer is empty.
	var drained []string
	for {
		items := b.Drain("s")
		for _, it := range items {
			drained = append(drained, it.Text)
		}
		select {
		case <-addDone:
			if len(items) == 0 {
				close(stopReorder)
				reorderWG.Wait()
				// Whatever survived the pressure joins the accounting.
				for _, it := range b.List("s") {
					drained = append(drained, it.Text)
				}
				goto account
			}
		default:
			runtime.Gosched()
		}
	}
account:
	if len(drained) != len(added) {
		t.Fatalf("collected %d items, want %d", len(drained), len(added))
	}
	seen := make(map[string]int, len(added))
	for _, txt := range drained {
		seen[txt]++
		if !added[txt] {
			t.Fatalf("unknown item %q survived the pressure", txt)
		}
	}
	for txt, n := range seen {
		if n != 1 {
			t.Fatalf("item %q seen %d times, want exactly once", txt, n)
		}
	}
}
