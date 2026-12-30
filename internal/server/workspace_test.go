package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Given an empty root, When buildWorkspaceTree runs,
// Then it yields nil.
func TestBuildWorkspaceTreeEmptyRoot(t *testing.T) {
	if tree := buildWorkspaceTree(""); tree != nil {
		t.Fatalf("empty root tree = %+v, want nil", tree)
	}
}

// Given a missing directory, When walkWorkspace walks it,
// Then it yields nil.
func TestWalkWorkspaceMissing(t *testing.T) {
	dir := t.TempDir()
	if node := walkWorkspace(dir, filepath.Join(dir, "missing"), 0); node != nil {
		t.Fatalf("missing dir node = %+v, want nil", node)
	}
}

// Given a directory chain deeper than the cap,
// When walkWorkspace descends,
// Then it stops at exactly workspaceMaxDepth levels.
func TestWalkWorkspaceDepthCap(t *testing.T) {
	root := t.TempDir()
	// Chain one dir deeper than workspaceMaxDepth.
	deep := root
	for range workspaceMaxDepth + 3 {
		deep = filepath.Join(deep, "d")
	}
	if err := os.MkdirAll(filepath.Join(deep, "beyond"), 0o755); err != nil {
		t.Fatal(err)
	}

	node := walkWorkspace(root, root, 0)
	depth := 0
	for len(node.Children) > 0 {
		node = node.Children[0]
		depth++
	}
	if depth != workspaceMaxDepth {
		t.Fatalf("walked %d levels, want the %d-level cap", depth, workspaceMaxDepth)
	}
}

// Given a directory with more entries than the cap,
// When walkWorkspace lists it,
// Then it returns exactly workspaceMaxEntries children.
func TestWalkWorkspaceEntryCap(t *testing.T) {
	dir := t.TempDir()
	for i := range workspaceMaxEntries + 50 {
		p := filepath.Join(dir, fmt.Sprintf("f%04d", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := walkWorkspace(dir, dir, 0)
	if len(node.Children) != workspaceMaxEntries {
		t.Fatalf("children = %d, want the %d cap", len(node.Children), workspaceMaxEntries)
	}
}

// Given a permission-locked directory (non-root), When walkWorkspace walks it,
// Then the dir itself still yields a childless dir node instead of failing.
func TestWalkWorkspaceUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits are not enforced")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	// The dir itself still yields a (childless) node instead of failing.
	node := walkWorkspace(dir, locked, 0)
	if node == nil || node.Kind != "dir" || len(node.Children) != 0 {
		t.Fatalf("unreadable dir node = %+v", node)
	}
}

// Given mixed absolute/relative inputs that cannot be made relative,
// When nodePath computes labels,
// Then the base name is the fallback and normal paths relativize.
func TestNodePathRelError(t *testing.T) {
	// Mixed absolute/relative inputs cannot be made relative: the base name
	// is the fallback.
	if got := nodePath("rel-root", "/abs/child.txt"); got != "child.txt" {
		t.Fatalf("nodePath rel fallback = %q, want child.txt", got)
	}
	if got := nodePath("/root", "/root"); got != "root" {
		t.Fatalf("nodePath(root) = %q, want root", got)
	}
	if got := nodePath("/root", "/root/a/b.txt"); got != "a/b.txt" {
		t.Fatalf("nodePath nested = %q, want a/b.txt", got)
	}
}

// Given a workspace tree with nested dirs, inline markdown, an empty dir,
// and traversal/file/missing targets,
// When listWorkspaceListing serves root, sub and empty levels,
// Then each listing shows exactly one visible level with child dirs as
// leaf nodes, the empty dir marshals children: [], and the invalid targets
// answer errNotFound.
func TestListWorkspaceListing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "nested.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Root listing: exactly one visible level — child directories are
	// leaf nodes (no children key), markdown content rides inline.
	listing, err := listWorkspaceListing(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if listing.Name == "" || listing.Kind != "dir" {
		t.Fatalf("root listing node = %+v", listing)
	}
	if len(listing.Children) != 2 {
		t.Fatalf("root children = %d, want 2 (readme.md, sub)", len(listing.Children))
	}
	for _, c := range listing.Children {
		if c.Name == "sub" {
			if c.Children != nil {
				t.Fatalf("sub listing must be a leaf node, got children %d", len(c.Children))
			}
			continue
		}
		if c.Name == "readme.md" && c.Content != "hello" {
			t.Fatalf("readme content = %q, want hello", c.Content)
		}
	}

	// Subdirectory listing: the drill-down path, same one-level shape.
	sub, err := listWorkspaceListing(root, "sub")
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.Children) != 2 {
		t.Fatalf("sub children = %d, want 2 (deeper, nested.txt)", len(sub.Children))
	}
	for _, c := range sub.Children {
		if c.Name == "deeper" && c.Children != nil {
			t.Fatalf("deeper must be a leaf node in the listing")
		}
	}

	// An empty directory's listing carries children: [] (never an absent
	// key — the lazy tree distinguishes loaded-empty from not-loaded).
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty, err := listWorkspaceListing(root, "empty")
	if err != nil {
		t.Fatal(err)
	}
	if empty.Children == nil || len(empty.Children) != 0 {
		t.Fatalf("empty listing children = %+v, want non-nil empty slice", empty.Children)
	}
	b, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"children":[]`) {
		t.Fatalf("empty listing must marshal children: [], got %s", b)
	}

	// Traversal and file targets answer not-found.
	if _, err := listWorkspaceListing(root, "../sibling"); err != errNotFound {
		t.Fatalf("traversal listing err = %v, want errNotFound", err)
	}
	if _, err := listWorkspaceListing(root, "readme.md"); err != errNotFound {
		t.Fatalf("file target listing err = %v, want errNotFound", err)
	}
	if _, err := listWorkspaceListing(root, "missing"); err != errNotFound {
		t.Fatalf("missing target listing err = %v, want errNotFound", err)
	}
}

// Given an os.Root volume with files and a sub dir,
// When listVolumeListing serves root and sub levels,
// Then listings resolve inside the jail, traversal escapes and file
// targets answer errNotFound.
func TestListVolumeListing(t *testing.T) {
	vol := t.TempDir()
	if err := os.MkdirAll(filepath.Join(vol, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vol, "sub", "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vol, "outside.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(vol)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	listing, err := listVolumeListing(root, "vol", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Children) != 2 {
		t.Fatalf("volume root children = %d, want 2", len(listing.Children))
	}
	sub, err := listVolumeListing(root, "vol", "sub")
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.Children) != 1 || sub.Children[0].Name != "a.txt" {
		t.Fatalf("volume sub children = %+v", sub.Children)
	}
	// The jail refuses escapes; a file target is not a directory.
	if _, err := listVolumeListing(root, "vol", "../vol/sub"); err != errNotFound {
		t.Fatalf("volume traversal err = %v, want errNotFound", err)
	}
	if _, err := listVolumeListing(root, "vol", "outside.txt"); err != errNotFound {
		t.Fatalf("volume file target err = %v, want errNotFound", err)
	}
}

// Given dotfiles, known configs, code files, extension-less and binary
// names,
// When isPreviewable classifies each,
// Then known dotfile configs and text/code extensions preview while
// unknown dotfiles, extension-less and binary types do not.
// Given the previewable gate, When names across the extension spectrum
// are checked, Then extensionless files (Makefile, LICENSE, Dockerfile)
// count as text — the utf8 validation in readWorkspaceFile rejects real
// binaries afterwards — dotfiles need a known whole name, known text
// extensions pass, and binary extensions fail.
func TestIsPreviewable(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{".gitignore", true},
		{".env", true},
		{".editorconfig", true},
		{".npmrc", true},
		{".nvmrc", true},
		{".gitattributes", true},
		{".unknownrc", false},
		{".config", false}, // dotfile without a known name
		{"main.go", true},
		{"app.css", true},
		{"Makefile", true},   // extensionless: text by convention
		{"LICENSE", true},    // extensionless: text by convention
		{"Dockerfile", true}, // extensionless: text by convention
		{"photo.png", false},
		{"archive.zip", false},
	}
	for _, c := range cases {
		if got := isPreviewable(c.name); got != c.want {
			t.Errorf("isPreviewable(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

// Given an empty root, blank path, oversized file, invalid UTF-8 content
// and a directory target,
// When readWorkspaceFile reads each,
// Then the errors map to errNotFound, errFileTooLarge and
// errNotPreviewable respectively.
func TestReadWorkspaceFileErrors(t *testing.T) {
	root := t.TempDir()
	// Empty root / blank rel path.
	if _, err := readWorkspaceFile("", "x.go", 0); !errors.Is(err, errNotFound) {
		t.Fatalf("empty root err = %v", err)
	}
	if _, err := readWorkspaceFile(root, "   ", 0); !errors.Is(err, errNotFound) {
		t.Fatalf("blank rel err = %v", err)
	}

	// Oversized previewable file.
	big := filepath.Join(root, "big.txt")
	if err := os.WriteFile(big, make([]byte, workspaceMaxFilePreview+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkspaceFile(root, "big.txt", 0); !errors.Is(err, errFileTooLarge) {
		t.Fatalf("oversized err = %v, want errFileTooLarge", err)
	}

	// Invalid UTF-8 content in a previewable type.
	bin := filepath.Join(root, "bin.txt")
	if err := os.WriteFile(bin, []byte{0xff, 0xfe, 'h', 'i'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkspaceFile(root, "bin.txt", 0); !errors.Is(err, errNotPreviewable) {
		t.Fatalf("binary err = %v, want errNotPreviewable", err)
	}

	// A directory is not a previewable file.
	if _, err := readWorkspaceFile(root, ".", 0); !errors.Is(err, errNotFound) {
		t.Fatalf("dir err = %v, want errNotFound", err)
	}
}

// Given a permission-locked file whose stat succeeds but read fails
// (non-root),
// When readWorkspaceFile reads it,
// Then the failure maps to errNotFound (404).
func TestReadWorkspaceFileUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits are not enforced")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked.txt")
	if err := os.WriteFile(locked, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	// Stat succeeds, the read does not: mapped to 404.
	if _, err := readWorkspaceFile(root, "locked.txt", 0); !errors.Is(err, errNotFound) {
		t.Fatalf("unreadable err = %v, want errNotFound", err)
	}
}
