package agent

import (
	"github.com/projanvil/woca/engine/memory"

	"strings"
	"testing"
)

// TestMemoryScopeIsolatesConcurrentRuns: given two concurrent runs each
// doing Begin/TakeAttachments with their own scope (reworked from the
// original case that acknowledged the clobbering),
// When each takes attachments,
// Then neither overwrites the other — each run gets only its own hit, and a
// second take is empty (Take clears the scope).
func TestMemoryScopeIsolatesConcurrentRuns(t *testing.T) {
	m := &memoryRuntime{}
	ctxA := WithMemoryScope(t.Context())
	ctxB := WithMemoryScope(t.Context())

	scopeA, scopeB := memoryScopeFrom(ctxA), memoryScopeFrom(ctxB)
	scopeA.engineHits = []memory.Hit{{ID: "a-1", Summary: "alpha", Content: "alpha"}}
	scopeB.engineHits = []memory.Hit{{ID: "b-1", Summary: "beta", Content: "beta"}}

	gotA := m.TakeAttachments(ctxA)
	if len(gotA) != 1 || !strings.Contains(gotA[0].Content, "alpha") {
		t.Fatalf("run A got %+v, want alpha attachment", gotA)
	}
	gotB := m.TakeAttachments(ctxB)
	if len(gotB) != 1 || !strings.Contains(gotB[0].Content, "beta") {
		t.Fatalf("run B got %+v, want beta attachment", gotB)
	}
	// A second take is empty (Take clears the scope)
	if again := m.TakeAttachments(ctxA); len(again) != 0 {
		t.Fatalf("second take = %+v, want empty", again)
	}
}

// TestTakeAttachmentsFallbackWithoutScope: given prefetch hits on the
// agent-level fields and no scope in ctx,
// When TakeAttachments runs,
// Then it falls back to those fields — the CLI single-run path must not
// regress.
func TestTakeAttachmentsFallbackWithoutScope(t *testing.T) {
	m := &memoryRuntime{}
	m.prefetch.engineHits = []memory.Hit{{ID: "x", Summary: "legacy", Content: "legacy"}}
	got := m.TakeAttachments(t.Context())
	if len(got) != 1 {
		t.Fatalf("fallback take = %+v, want 1 attachment", got)
	}
}
