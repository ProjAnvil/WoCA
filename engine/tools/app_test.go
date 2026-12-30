package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runws"
)

// appInvoke runs one AppWrite call against a fresh tool bound to dir, a fake
// executor and an empty history, returning the fake for side-effect checks.
func appInvoke(t *testing.T, dir string, ctx context.Context, args map[string]any) (*fakeExecutor, error) {
	t.Helper()
	fake := &fakeExecutor{}
	tool := AppWriteTool(NewDir(dir), NewFileHistory(), 0, func(context.Context) executor.Executor { return fake })
	_, err := tool.Invoke(ctx, args)
	return fake, err
}

// Given a valid AppWrite call against a fake executor,
// When the tool runs,
// Then it MkdirAlls .woca/apps under the run workspace at 0755, writes the
// bytes at 0644, and reports the title, byte count and workspace-relative
// path.
func TestAppWriteWritesUnderAppsDir(t *testing.T) {
	dir := t.TempDir()
	fake, err := appInvoke(t, dir, t.Context(), map[string]any{
		"title": "Cost Explorer",
		"slug":  "cost-explorer",
		"html":  "<html><body>hi</body></html>",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(dir, ".woca", "apps")
	if len(fake.mkdirs) != 1 || fake.mkdirs[0].path != wantDir || fake.mkdirs[0].perm != 0o755 {
		t.Fatalf("mkdirs = %+v", fake.mkdirs)
	}
	wantPath := filepath.Join(wantDir, "cost-explorer.html")
	if len(fake.writes) != 1 {
		t.Fatalf("writes = %+v", fake.writes)
	}
	if w := fake.writes[0]; w.path != wantPath || string(w.data) != "<html><body>hi</body></html>" || w.perm != 0o644 {
		t.Fatalf("write = %+v", w)
	}
}

// Given a run context carrying a workspace while the dir layer has entered a
// worktree,
// When AppWrite writes,
// Then the app lands under the run workspace root (BaseFor), not the
// worktree, so the chat card can fetch it from the session workspace.
func TestAppWritePinsToRunWorkspaceNotWorktree(t *testing.T) {
	base := t.TempDir()
	ws := t.TempDir()
	worktree := t.TempDir()
	d := NewDir(base)
	ctx := runws.With(t.Context(), ws)
	d.Enter(ctx, worktree)

	fake := &fakeExecutor{}
	tool := AppWriteTool(d, NewFileHistory(), 0, func(context.Context) executor.Executor { return fake })
	if _, err := tool.Invoke(ctx, map[string]any{
		"title": "Board",
		"slug":  "board",
		"html":  "<html></html>",
	}); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(ws, ".woca", "apps", "board.html")
	if len(fake.writes) != 1 || fake.writes[0].path != wantPath {
		t.Fatalf("writes = %+v, want %s", fake.writes, wantPath)
	}
}

// Given AppWrite calls with invalid titles, slugs, or content,
// When the tool validates,
// Then each rejects with the specified copy and writes nothing.
func TestAppWriteValidation(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "empty title",
			args: map[string]any{"title": "  ", "slug": "x", "html": "<html></html>"},
			want: "title is required (1-80 characters)",
		},
		{
			name: "long title",
			args: map[string]any{"title": strings.Repeat("t", 81), "slug": "x", "html": "<html></html>"},
			want: "title is required (1-80 characters)",
		},
		{
			name: "empty slug",
			args: map[string]any{"title": "T", "slug": "", "html": "<html></html>"},
			want: "slug must be 1-64 characters of a-z, 0-9, -",
		},
		{
			name: "uppercase slug",
			args: map[string]any{"title": "T", "slug": "CostExplorer", "html": "<html></html>"},
			want: "slug must be 1-64 characters of a-z, 0-9, -",
		},
		{
			name: "slug with separators",
			args: map[string]any{"title": "T", "slug": "a/b", "html": "<html></html>"},
			want: "slug must be 1-64 characters of a-z, 0-9, -",
		},
		{
			name: "hidden-file slug",
			args: map[string]any{"title": "T", "slug": ".hidden", "html": "<html></html>"},
			want: "slug must be 1-64 characters of a-z, 0-9, -",
		},
		{
			name: "overlong slug",
			args: map[string]any{"title": "T", "slug": strings.Repeat("a", 65), "html": "<html></html>"},
			want: "slug must be 1-64 characters of a-z, 0-9, -",
		},
		{
			name: "empty html",
			args: map[string]any{"title": "T", "slug": "x", "html": ""},
			want: "app content is required",
		},
		{
			name: "over byte limit",
			args: map[string]any{"title": "T", "slug": "x", "html": strings.Repeat("x", 17)},
			want: "over the 16-byte limit",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := &fakeExecutor{}
			tool := AppWriteTool(NewDir(dir), NewFileHistory(), 16, func(context.Context) executor.Executor { return fake })
			_, err := tool.Invoke(t.Context(), tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(fake.writes) != 0 {
				t.Fatalf("writes = %+v, want none", fake.writes)
			}
		})
	}
}

// Given a fresh app write through the local executor and the shared file
// history,
// When the run undoes,
// Then the app file is removed and the undo description reports a removed
// file.
func TestAppWriteIsUndoable(t *testing.T) {
	ws := t.TempDir()
	ctx := runws.With(t.Context(), ws)
	d := NewDir(ws)
	fh := NewFileHistory()
	x := executor.NewLocal()
	tool := AppWriteTool(d, fh, 0, func(context.Context) executor.Executor { return x })

	res, err := tool.Invoke(ctx, map[string]any{
		"title": "Planner",
		"slug":  "planner",
		"html":  "<html></html>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, `Wrote app "Planner" (13 bytes) to .woca/apps/planner.html`) {
		t.Fatalf("content = %q", res.Content)
	}
	rel := filepath.Join(ws, ".woca", "apps", "planner.html")
	if _, err := os.Stat(rel); err != nil {
		t.Fatal(err)
	}

	desc, err := fh.Undo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(desc, "Undid change to") || !strings.Contains(desc, "(file removed)") {
		t.Fatalf("undo desc = %q", desc)
	}
	if _, err := os.Stat(rel); !os.IsNotExist(err) {
		t.Fatalf("file still exists after undo: %v", err)
	}
}

// Given a workspace with an existing app file (same slug, an earlier
// iteration),
// When AppWrite rewrites it and the run undoes,
// Then the previous bytes come back — rewriting an app is a reversible
// change, not a lost one.
func TestAppWriteOverwriteIsUndoable(t *testing.T) {
	ws := t.TempDir()
	ctx := runws.With(t.Context(), ws)
	rel := filepath.Join(ws, ".woca", "apps", "board.html")
	if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rel, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := NewDir(ws)
	fh := NewFileHistory()
	tool := AppWriteTool(d, fh, 0, func(context.Context) executor.Executor { return executor.NewLocal() })
	if _, err := tool.Invoke(ctx, map[string]any{
		"title": "Board",
		"slug":  "board",
		"html":  "<html>new</html>",
	}); err != nil {
		t.Fatal(err)
	}

	desc, err := fh.Undo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(desc, "Undid change to") {
		t.Fatalf("undo desc = %q", desc)
	}
	data, err := os.ReadFile(rel)
	if err != nil || string(data) != "old" {
		t.Fatalf("after undo: data = %q err = %v", data, err)
	}
}
