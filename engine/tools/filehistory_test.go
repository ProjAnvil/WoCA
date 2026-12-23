package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/platform/executor/fakesandbox"
	"github.com/projanvil/woca/engine/runexec"
	"github.com/projanvil/woca/engine/runws"
)

// nilCtx satisfies Registry.Execute's context parameter in tests.
func nilCtx() context.Context { return context.Background() }

// newHistoryDir creates a temp workdir.
func newHistoryDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// Given a creation coalesced with a consecutive edit of the same file,
// When undo and redo run,
// Then undo deletes the file with nothing further to undo and redo restores
// the latest content.
func TestFileHistoryUndoRedoCycle(t *testing.T) {
	dir := newHistoryDir(t)
	h := NewFileHistory()
	path := filepath.Join(dir, "a.txt")

	// Creation: Before is nil.
	h.Record(nilCtx(), path, nil, []byte("v1"))
	// Edit: v1 -> v2 coalesces with the creation (same path, consecutive).
	h.Record(nilCtx(), path, []byte("v1"), []byte("v2"))

	if out, err := h.Undo(nilCtx()); err != nil || out == "" {
		t.Fatalf("undo: %q %v", out, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("undo of a creation must delete the file, stat err = %v", err)
	}
	// The coalesced step means a second undo has nothing for this file.
	if n, _ := h.Counts(nilCtx()); n != 0 {
		t.Fatalf("creation+edit should coalesce to one undo step, undoable = %d", n)
	}

	if out, err := h.Redo(nilCtx()); err != nil || out == "" {
		t.Fatalf("redo: %q %v", out, err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "v2" {
		t.Fatalf("redo restored %q, want v2 (latest After)", got)
	}
}

// Given edits to two files,
// When one undo runs and a new change lands,
// Then the LIFO undo restores the newest file and the new change clears
// the redo stack.
func TestFileHistorySeparateStepsPerFile(t *testing.T) {
	dir := newHistoryDir(t)
	h := NewFileHistory()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")

	h.Record(nilCtx(), a, []byte("a0"), []byte("a1"))
	h.Record(nilCtx(), b, []byte("b0"), []byte("b1"))
	if n, _ := h.Counts(nilCtx()); n != 2 {
		t.Fatalf("undoable = %d, want 2", n)
	}

	if _, err := h.Undo(nilCtx()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(b)
	if string(got) != "b0" {
		t.Fatalf("b = %q after undo, want b0 (LIFO)", got)
	}
	// A new change clears the redo stack.
	h.Record(nilCtx(), a, []byte("a1"), []byte("a2"))
	if _, r := h.Counts(nilCtx()); r != 0 {
		t.Fatalf("redoable = %d after new change, want 0", r)
	}
}

// Given a 0600 file rewritten by the registry's Write and then Edit,
// When each operation is undone,
// Then the original bytes and permissions are restored both times.
func TestRegistryUndoRestoresMode(t *testing.T) {
	dir := newHistoryDir(t)
	reg := NewRegistry(dir)
	h := reg.FileHistory()

	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := reg.Execute(nilCtx(), "Write", map[string]any{"file_path": path, "content": "replaced"})
	if strings.HasPrefix(res.Content, "Error") {
		t.Fatalf("Write failed: %s", res.Content)
	}
	if out, err := h.Undo(nilCtx()); err != nil || out == "" {
		t.Fatalf("undo: %q %v", out, err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "original" {
		t.Fatalf("content = %q, want original", got)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode not preserved: %v %v", fi.Mode(), err)
	}

	// Edit path records and undoes too.
	res = reg.Execute(nilCtx(), "Edit", map[string]any{"file_path": path, "old_string": "original", "new_string": "edited"})
	if strings.HasPrefix(res.Content, "Error") {
		t.Fatalf("Edit failed: %s", res.Content)
	}
	if _, err := h.Undo(nilCtx()); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	if string(got) != "original" {
		t.Fatalf("content = %q after edit undo, want original", got)
	}
}

// Given empty stacks, When Undo and Redo run, Then each reports "nothing
// to undo/redo" without error.
func TestUndoRedoEmpty(t *testing.T) {
	h := NewFileHistory()
	if out, err := h.Undo(nilCtx()); err != nil || out != "nothing to undo" {
		t.Fatalf("empty undo: %q %v", out, err)
	}
	if out, err := h.Redo(nilCtx()); err != nil || out != "nothing to redo" {
		t.Fatalf("empty redo: %q %v", out, err)
	}
}

// Given an undo whose restore target directory is unwritable,
// When the undo fails and the directory becomes writable again,
// Then the step stays on the undo stack (not lost between stacks) and the
// retry deletes the file cleanly.
func TestUndoApplyFailureKeepsStep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := NewFileHistory()
	h.Record(nilCtx(), path, nil, []byte("new"))

	// Make the restore unwritable: the undo must fail but leave the step in
	// the undo stack instead of losing it between the stacks.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := h.Undo(nilCtx()); err == nil {
		t.Fatal("undo should fail on an unwritable directory")
	}
	undo, redo := h.Counts(nilCtx())
	if undo != 1 || redo != 0 {
		t.Fatalf("counts after failed undo = %d/%d, want 1/0 (step must stay undoable)", undo, redo)

	}

	// Once writable again the same step undoes cleanly.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Undo(nilCtx()); err != nil {
		t.Fatalf("retry undo: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file should be removed after undo, stat err = %v", err)
	}
}

// Given history recorded in two run-scoped workspaces,
// When one scope is undone,
// Then only that scope's file is removed and the other scope plus the
// undecorated default scope stay independent.
func TestFileHistoryScopedPerRunWorkspace(t *testing.T) {
	dirA := newHistoryDir(t)
	dirB := newHistoryDir(t)
	h := NewFileHistory()
	ctxA := runws.With(t.Context(), dirA)
	ctxB := runws.With(t.Context(), dirB)

	pathA := filepath.Join(dirA, "a.txt")
	pathB := filepath.Join(dirB, "b.txt")
	write := func(p, content string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(pathA, "A1")
	h.Record(ctxA, pathA, nil, []byte("A1"))
	write(pathB, "B1")
	h.Record(ctxB, pathB, nil, []byte("B1"))

	// Undoing A's scope must not touch B's stack or files.
	if out, err := h.Undo(ctxA); err != nil || !strings.Contains(out, "a.txt") {
		t.Fatalf("undo A = %q, %v", out, err)
	}
	if _, err := os.Stat(pathA); !os.IsNotExist(err) {
		t.Fatal("undo A should remove the file it created")
	}
	data, err := os.ReadFile(pathB)
	if err != nil || string(data) != "B1" {
		t.Fatalf("B's file must be untouched, got %q, %v", data, err)
	}
	if undo, redo := h.Counts(ctxA); undo != 0 || redo != 1 {
		t.Fatalf("A counts = %d/%d, want 0/1", undo, redo)
	}
	if undo, redo := h.Counts(ctxB); undo != 1 || redo != 0 {
		t.Fatalf("B counts = %d/%d, want 1/0", undo, redo)
	}

	// The undecorated (default) scope stays separate from both.
	if out, _ := h.Undo(t.Context()); out != "nothing to undo" {
		t.Fatalf("default scope undo = %q, want nothing to undo", out)
	}
}

// Given two recorded steps,
// When Pending is taken and the returned slice is mutated,
// Then it reflects the stack's contents and the stack itself is unchanged
// (detached copy).
func TestFileHistoryPendingCopiesStack(t *testing.T) {
	dir := newHistoryDir(t)
	h := NewFileHistory()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	h.Record(nilCtx(), a, []byte("a1"), []byte("a2"))
	h.Record(nilCtx(), b, []byte("b1"), []byte("b2"))

	pending := h.Pending(nilCtx())
	if len(pending) != 2 || pending[0].Path != a || pending[1].Path != b {
		t.Fatalf("pending = %+v", pending)
	}
	if string(pending[0].Before) != "a1" || string(pending[0].After) != "a2" {
		t.Fatalf("pending bytes = %q -> %q", pending[0].Before, pending[0].After)
	}
	// The copy is detached: mutating it must not touch the stack.
	pending[0].Path = "mutated"
	if again := h.Pending(nilCtx()); again[0].Path != a {
		t.Fatalf("Pending must return a copy, got %q", again[0].Path)
	}
}

// Given three recorded steps,
// When UndoSteps asks for two, then five, then one,
// Then the batch restores each on-disk prior state, over-asking clamps at
// the stack depth without error, and an empty stack applies nothing.
func TestFileHistoryUndoStepsBatchesAndStops(t *testing.T) {
	dir := newHistoryDir(t)
	h := NewFileHistory()
	for i, name := range []string{"a.txt", "b.txt", "c.txt"} {
		p := filepath.Join(dir, name)
		h.Record(nilCtx(), p, []byte("v1"), []byte("v2"))
		_ = i
	}
	// Undo two of the three; each undo restores the on-disk v1.
	applied, summary, err := h.UndoSteps(nilCtx(), 2)
	if err != nil || applied != 2 || summary == "" {
		t.Fatalf("UndoSteps = %d, %q, %v", applied, summary, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "c.txt")); string(got) != "v1" {
		t.Fatalf("c.txt = %q, want v1", got)
	}
	if undoN, _ := h.Counts(nilCtx()); undoN != 1 {
		t.Fatalf("remaining undoable = %d, want 1", undoN)
	}
	// Over-asking clamps at the stack depth without error.
	applied, _, err = h.UndoSteps(nilCtx(), 5)
	if err != nil || applied != 1 {
		t.Fatalf("over-ask UndoSteps = %d, %v", applied, err)
	}
	if applied, summary, _ := h.UndoSteps(nilCtx(), 1); applied != 0 || summary != "" {
		t.Fatalf("empty stack UndoSteps = %d, %q", applied, summary)
	}
}

// Given interleaved edits to two files,
// When UndoThroughPath targets the file whose step sits under another's,
// Then every step above it reverts, the earlier edit stays, and an unknown
// path is a no-op rather than an error.
func TestFileHistoryUndoThroughPathUnwindsAboveIt(t *testing.T) {
	dir := newHistoryDir(t)
	h := NewFileHistory()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	// a edited first, then b, then a again (non-consecutive for a).
	h.Record(nilCtx(), a, []byte("a1"), []byte("a2"))
	h.Record(nilCtx(), b, []byte("b1"), []byte("b2"))
	h.Record(nilCtx(), a, []byte("a2"), []byte("a3"))

	applied, _, err := h.UndoThroughPath(nilCtx(), b)
	if err != nil || applied != 2 {
		t.Fatalf("UndoThroughPath(b) = %d, %v; b's step sits under a's second edit, both must revert", applied, err)
	}
	if got, _ := os.ReadFile(b); string(got) != "b1" {
		t.Fatalf("b.txt = %q, want b1", got)
	}
	if got, _ := os.ReadFile(a); string(got) != "a2" {
		t.Fatalf("a.txt = %q, want a2 (only the second a-edit reverted)", got)
	}
	if n, _ := h.Counts(nilCtx()); n != 1 {
		t.Fatalf("remaining undoable = %d, want 1 (the first a-edit)", n)
	}
	// Unknown path is a no-op, not an error.
	if applied, summary, err := h.UndoThroughPath(nilCtx(), filepath.Join(dir, "zz.txt")); err != nil || applied != 0 || summary == "" {
		t.Fatalf("unknown path = %d, %q, %v", applied, summary, err)
	}
}

// Given history with a recorded step and a ctx carrying a sandbox executor
// (design §10.1 C-2),
// When Undo and Redo run sandboxed and then Undo runs locally,
// Then both sandboxed operations refuse with ErrSandboxUnsupported (host
// bytes must not be restored from a sandbox run) while the local undo
// still works.
func TestFileHistorySandboxGate(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(a, []byte("a1"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := NewFileHistory()
	h.Record(nilCtx(), a, nil, []byte("a1"))

	sbx, err := executor.NewSandbox(executor.SandboxConfig{Endpoint: fakesandbox.Addr(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sbx.Close() }()
	ctx := runexec.WithRunExecutor(nilCtx(), sbx)

	if _, err := h.Undo(ctx); !errors.Is(err, executor.ErrSandboxUnsupported) {
		t.Fatalf("Undo under sandbox = %v, want ErrSandboxUnsupported", err)
	}
	if _, err := h.Redo(ctx); !errors.Is(err, executor.ErrSandboxUnsupported) {
		t.Fatalf("Redo under sandbox = %v, want ErrSandboxUnsupported", err)
	}

	// Local runs (no injection) keep the undo working.
	if desc, err := h.Undo(nilCtx()); err != nil || desc == "" {
		t.Fatalf("Undo without sandbox = %q, %v", desc, err)
	}
}
