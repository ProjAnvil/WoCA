package scvidx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/memory"
)

// newMem builds the engine's in-memory store (the inject contract is
// engine-wide, so the default implementation is a fair test double).
func newMem(t *testing.T) *memory.InMemory {
	t.Helper()
	eng := memory.NewInMemory()
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

// Given a workspace holding a stale scv memory from a previous index and
// an unrelated memory, and a done run with one real document plus a
// non-document graph snapshot, When Inject runs, Then it forgets exactly
// the stale scv memory, keeps the unrelated one, and stores the document
// and manifest as the only two scv memories at workspace scope.
func TestInjectStoresAndPurges(t *testing.T) {
	eng := newMem(t)
	ctx := t.Context()
	dir := t.TempDir()

	// A stale scv memory from a previous index, plus an unrelated one.
	stale, err := eng.Remember(ctx, "/ws", "SCV code index old: 2 documents", DocTags, SourceTag)
	if err != nil {
		t.Fatal(err)
	}
	other, err := eng.Remember(ctx, "/ws", "user fact", nil, "woca:tool")
	if err != nil {
		t.Fatal(err)
	}

	// One document produced by the new run; the graph snapshot is not a
	// document and must be ignored.
	doc := filepath.Join(dir, "SUMMARY.md")
	if err := os.WriteFile(doc, []byte("# summary\nfiber app, three packages"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := RunResult{
		State: StateDone, OutputDir: dir,
		Docs: []string{doc, filepath.Join(dir, "structure.vg")},
	}

	out, err := Inject(ctx, eng, "/ws", res, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if out.Forgotten != 1 || out.Stored != 2 || out.Dropped != 0 {
		t.Fatalf("inject = %+v", out)
	}

	// The stale scv memory is gone; the unrelated one survives; exactly
	// two scv memories remain (document + manifest) at the workspace scope.
	hits, err := eng.List(ctx, "/ws", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	scv, kept := 0, false
	for _, h := range hits {
		if h.Source == SourceTag {
			scv++
		}
		if h.ID == other {
			kept = true
		}
		if h.ID == stale {
			t.Fatal("stale scv memory survived the purge")
		}
	}
	if scv != 2 {
		t.Fatalf("scv memories = %d (want 2: document + manifest)", scv)
	}
	if !kept {
		t.Fatal("unrelated memory was purged")
	}
}

// Given a workspace with one existing scv memory, When Inject runs with a
// skipped run result, Then nothing is forgotten or stored and the memory
// survives untouched.
func TestInjectSkippedRunIsNoop(t *testing.T) {
	eng := newMem(t)
	ctx := t.Context()
	if _, err := eng.Remember(ctx, "/ws", "SCV code index old", DocTags, SourceTag); err != nil {
		t.Fatal(err)
	}
	out, err := Inject(ctx, eng, "/ws", RunResult{State: StateSkipped}, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if out.Forgotten != 0 || out.Stored != 0 {
		t.Fatalf("skipped inject = %+v", out)
	}
	hits, _ := eng.List(ctx, "/ws", "", 10, 0)
	if len(hits) != 1 {
		t.Fatalf("skipped run must keep memories, got %d", len(hits))
	}
}

// Given docs in shuffled order plus an unknown markdown stem and a
// non-md file, When collectDocs runs, Then priority stems come first
// (SUMMARY, ARCHITECTURE, README, FILE_INDEX), unknown markdown follows in
// listing order, and non-md files never make the cut.
func TestInjectDocSelectionOrder(t *testing.T) {
	dir := t.TempDir()
	docs := []string{"FILE_INDEX.md", "README.md", "ARCHITECTURE.md", "SUMMARY.md", "notes.txt"}
	var paths []string
	for _, n := range docs {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	// Priority order first; unknown markdown stems follow in listing
	// order; non-md files never make the cut.
	markdown := filepath.Join(dir, "NOTES.md")
	if err := os.WriteFile(markdown, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, markdown)
	got := collectDocs(RunResult{Docs: paths})
	stems := make([]string, 0, len(got))
	for _, d := range got {
		stems = append(stems, d.name)
	}
	want := "SUMMARY, ARCHITECTURE, README, FILE_INDEX, NOTES"
	if strings.Join(stems, ", ") != want {
		t.Fatalf("doc order = %v", stems)
	}
}

// Given a document larger than MaxDocBytes, When readDoc runs, Then it
// returns exactly MaxDocBytes.
func TestReadDocCaps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.md")
	big := strings.Repeat("a", MaxDocBytes+512)
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readDoc(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxDocBytes {
		t.Fatalf("capped read = %d", len(got))
	}
}
