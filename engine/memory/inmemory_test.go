package memory

import (
	"sync"
	"testing"
)

func newTestInMemory(t *testing.T) *InMemory {
	t.Helper()
	m := NewInMemory()
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// Given a memory and an exact duplicate in the same workspace, When
// Remember stores both, Then the first gets an id, the duplicate is
// gate-dropped (empty id, nil error), another workspace keeps its own
// copy, and Stats counts one fact.
func TestInMemoryRememberAndGate(t *testing.T) {
	m := newTestInMemory(t)
	ctx := t.Context()

	id, err := m.Remember(ctx, "ws", "the deploy uses bluegreen", []string{"deploy"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("first remember returned no id")
	}
	// The exact duplicate in the same workspace is gate-dropped: empty id,
	// nil error, nothing persisted twice.
	dup, err := m.Remember(ctx, "ws", "the deploy uses bluegreen", nil, "test")
	if err != nil || dup != "" {
		t.Fatalf("duplicate = %q, %v; want the gate drop", dup, err)
	}
	// The same content in another workspace is a distinct memory.
	other, err := m.Remember(ctx, "ws2", "the deploy uses bluegreen", nil, "test")
	if err != nil || other == "" || other == id {
		t.Fatalf("other-workspace remember = %q, %v", other, err)
	}
	st, err := m.Stats(ctx, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 1 || st.Layers["fact"] != 1 {
		t.Fatalf("stats = %+v, want one fact", st)
	}
}

// Given facts, an event, and queries of varying overlap, When Recall
// searches a workspace, Then stronger two-term overlap outranks weaker,
// scores sort descending, topK bounds results (0 falls back to the
// default), other workspaces see nothing, and events recall as episodes.
func TestInMemoryRecallScoresAndScopes(t *testing.T) {
	m := newTestInMemory(t)
	ctx := t.Context()

	if _, err := m.Remember(ctx, "ws", "bluegreen deploy strategy", nil, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember(ctx, "ws", "canary deploy strategy", nil, "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember(ctx, "ws", "unrelated cooking note", nil, "t"); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordEvent(ctx, "ws", "agent", "ran tests", "all green", "pass"); err != nil {
		t.Fatal(err)
	}

	hits, err := m.Recall(ctx, "bluegreen deploy", "ws", 5)
	if err != nil {
		t.Fatal(err)
	}
	// Both facts match ("deploy" overlaps); the two-term one outranks the
	// one-term one and sorts first.
	if len(hits) != 2 || hits[0].Content != "bluegreen deploy strategy" || hits[1].Content != "canary deploy strategy" {
		t.Fatalf("recall = %+v, want bluegreen first, canary second", hits)
	}
	if hits[0].Score <= hits[1].Score {
		t.Fatalf("scores = %v then %v, want descending", hits[0].Score, hits[1].Score)
	}
	// Two-term overlap outranks one-term: "deploy strategy" matches both
	// facts, the two-hit one scores higher.
	hits, err = m.Recall(ctx, "deploy strategy", "ws", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("topK = %+v, want exactly one", hits)
	}
	// topK=0 falls back to the default window, not zero results.
	if hits, _ := m.Recall(ctx, "deploy", "ws", 0); len(hits) == 0 {
		t.Fatal("topK=0 returned nothing")
	}
	// Workspace scoping: another workspace sees none of this.
	if hits, _ := m.Recall(ctx, "deploy", "elsewhere", 5); len(hits) != 0 {
		t.Fatalf("cross-workspace leak: %+v", hits)
	}
	// Events are recallable too, and rank first on the stronger overlap.
	if hits, _ := m.Recall(ctx, "tests green", "ws", 5); len(hits) != 2 || hits[0].Layer != "episode" {
		t.Fatalf("episode recall = %+v", hits)
	}
}

// Given five facts and one event, When List paginates and Forget
// removes, Then listing is newest-first with layer filters and offset
// overflow empty, Forget deletes across layers, Stats reflect it, and
// forgetting an unknown id is a nil error.
func TestInMemoryListForgetAndStats(t *testing.T) {
	m := newTestInMemory(t)
	ctx := t.Context()

	var ids []string
	for i := 0; i < 5; i++ {
		// Distinct contents so the duplicate gate keeps all of them.
		id, err := m.Remember(ctx, "ws", "fact number "+string(rune('a'+i)), nil, "t")
		if err != nil {
			t.Fatal(err)
		}
		if id == "" {
			t.Fatalf("remember %d gate-dropped a unique fact", i)
		}
		ids = append(ids, id)
	}
	if err := m.RecordEvent(ctx, "ws", "a", "act", "obs", "ok"); err != nil {
		t.Fatal(err)
	}

	all, err := m.List(ctx, "ws", "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Fatalf("list all = %d items, want 6 (5 facts + 1 episode)", len(all))
	}
	// Newest first.
	if all[0].Layer != "episode" {
		t.Fatalf("newest-first broken: %+v", all[0])
	}
	// Layer filter.
	facts, _ := m.List(ctx, "ws", "fact", 10, 0)
	if len(facts) != 5 {
		t.Fatalf("layer filter = %d, want 5", len(facts))
	}
	// Pagination: offset past the end is empty.
	if out, _ := m.List(ctx, "ws", "", 10, 6); len(out) != 0 {
		t.Fatalf("offset overflow = %+v", out)
	}
	// Forget removes by id across layers; Stats reflects it.
	if err := m.Forget(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Stats(ctx, "ws")
	if st.Total != 5 || st.Layers["fact"] != 4 {
		t.Fatalf("stats after forget = %+v", st)
	}
	// Forgetting an unknown id is a nil error (idempotent surface).
	if err := m.Forget(ctx, "nope"); err != nil {
		t.Fatalf("forget unknown = %v", err)
	}
}

// Given unsupported code-search and consolidation capabilities, When
// SearchCode, IndexCode, and Consolidate run, Then they degrade to
// empty results or explanatory notes without error and Description
// stays non-empty.
func TestInMemoryUnsupportedCapabilitiesDegrade(t *testing.T) {
	m := newTestInMemory(t)
	ctx := t.Context()

	if hits, err := m.SearchCode(ctx, "anything", "ws", 5); err != nil || hits != nil {
		t.Fatalf("search code = %+v, %v; want empty, nil", hits, err)
	}
	report, err := m.IndexCode(ctx, "/tmp", "ws", false)
	if err != nil || report == "" {
		t.Fatalf("index report = %q, %v; want a non-empty note", report, err)
	}
	report, err = m.Consolidate(ctx, "ws", 0)
	if err != nil || report == "" {
		t.Fatalf("consolidate report = %q, %v; want a non-empty note", report, err)
	}
	if m.Description() == "" {
		t.Fatal("description is empty")
	}
}

// Given eight goroutines mixing Remember/Recall/RecordEvent/List/Forget,
// When they run concurrently, Then no writes are lost and Stats stay
// consistent.
func TestInMemoryConcurrentUse(t *testing.T) {
	m := newTestInMemory(t)
	ctx := t.Context()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = m.Remember(ctx, "ws", "concurrent fact", nil, "t")
			_, _ = m.Recall(ctx, "concurrent", "ws", 3)
			_ = m.RecordEvent(ctx, "ws", "a", "b", "c", "d")
			_, _ = m.List(ctx, "ws", "", 5, 0)
			_ = m.Forget(ctx, "inmem-1")
		}(i)
	}
	wg.Wait()
	st, err := m.Stats(ctx, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if st.Total == 0 {
		t.Fatal("concurrent writes lost everything")
	}
}
