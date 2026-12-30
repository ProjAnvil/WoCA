// workspace.go powers the web workspace browser: file trees and listings
// (workspace plus configured volumes), depth/extension filtering, and
// capped file reads for previews.

package server

import (
	"cmp"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/projanvil/woca/engine/tools"
)

const (
	workspaceMaxDepth   = 6
	workspaceMaxEntries = 200
	workspaceMaxContent = 64 * 1024
	// workspaceMaxFilePreview bounds on-demand file previews served to the
	// right sidebar (larger than the inline markdown cap so real source files
	// render fully). App files under .woca/apps/ read with the apps-max-bytes
	// setting instead (the chat card's fetch path).
	workspaceMaxFilePreview = 256 * 1024
	// appsPreviewPrefix is the chat-card app directory — the same
	// confinement contract the AppWrite tool writes into (engine/tools'
	// exported AppsDir), so the two modules cannot drift.
	appsPreviewPrefix = tools.AppsDir + "/"
)

var (
	errNotPreviewable = errors.New("file type is not previewable")
	errFileTooLarge   = errors.New("file is too large to preview")
	errNotFound       = errors.New("file not found")
)

// workspaceExcluded are directory names skipped when walking the workdir.
var workspaceExcluded = map[string]bool{
	".git": true, "node_modules": true, "bin": true, "dist": true,
	"dist-demo": true, ".woca": true, "vendor": true, "build": true,
	".next": true, ".cache": true, "coverage": true, "__pycache__": true,
}

// markdownExts are file extensions previewable as Markdown in the UI.
var markdownExts = map[string]bool{
	".md": true, ".mdx": true, ".markdown": true,
}

// workspaceNode mirrors the frontend WorkspaceFile JSON shape.
type workspaceNode struct {
	Name     string           `json:"name"`
	Path     string           `json:"path"`
	Kind     string           `json:"kind"`
	Children []*workspaceNode `json:"children,omitempty"`
	Content  string           `json:"content,omitempty"`
}

// buildWorkspaceTree walks root (the agent workdir) into a bounded file tree.
// Markdown files include their content for inline preview; other files are
// listed without content.
func buildWorkspaceTree(root string) *workspaceNode {
	if root == "" {
		return nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	return walkWorkspace(abs, abs, 0)
}

func walkWorkspace(root, dir string, depth int) *workspaceNode {
	info, err := os.Stat(dir)
	if err != nil {
		return nil
	}
	node := &workspaceNode{
		Name: info.Name(),
		Path: nodePath(root, dir),
		Kind: "dir",
	}
	if depth >= workspaceMaxDepth {
		return node
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return node
	}
	dirRank := func(e os.DirEntry) int {
		if e.IsDir() {
			return 0
		}
		return 1
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Or(
			cmp.Compare(dirRank(a), dirRank(b)),
			cmp.Compare(a.Name(), b.Name()),
		)
	})

	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || workspaceExcluded[name] {
			continue
		}
		if len(node.Children) >= workspaceMaxEntries {
			break
		}
		p := filepath.Join(dir, name)
		if e.IsDir() {
			if child := walkWorkspace(root, p, depth+1); child != nil {
				node.Children = append(node.Children, child)
			}
			continue
		}
		f := &workspaceNode{Name: name, Path: nodePath(root, p), Kind: "file"}
		if markdownExts[strings.ToLower(filepath.Ext(name))] {
			if b, err := os.ReadFile(p); err == nil && len(b) <= workspaceMaxContent {
				f.Content = string(b)
			}
		}
		node.Children = append(node.Children, f)
	}
	return node
}

func nodePath(root, p string) string {
	if p == root {
		return filepath.Base(p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.Base(p)
	}
	return filepath.ToSlash(rel)
}

// --- lazy listing (GET /api/workspace/children) ---
//
// The full-tree contract above assumes a project-sized workspace; a
// workspace rooted at a huge directory (a home, say) makes it unusable.
// The lazy contract serves one directory per request: the panel fetches
// the root listing on open and a directory's listing on expand, so any
// workspace costs one small bounded request per view.

// workspaceListingDepth pins the walkers to one visible level: the target
// directory lists its immediate children, and each child comes back as a
// leaf (the walker refuses to recurse at workspaceMaxDepth).
const workspaceListingDepth = workspaceMaxDepth - 1

// workspaceListing is the children endpoint's body: the target directory's
// node with its immediate children ALWAYS present (an empty directory
// marshals children: [], never an absent key — the lazy tree tells
// loaded-empty from not-yet-loaded by the children key's absence). The
// shallow child directories themselves carry no children key until the
// frontend expands them and fetches their listing.
type workspaceListing struct {
	Name     string           `json:"name"`
	Path     string           `json:"path"`
	Kind     string           `json:"kind"`
	Children []*workspaceNode `json:"children"`
}

// listWorkspaceListing lists one directory lexically (personal edition,
// loopback trust). rel is the workspace-relative slash path ("" = root);
// traversal and file targets answer not-found. The per-directory filters,
// sort, entry cap and markdown inline content follow walkWorkspace
// exactly.
func listWorkspaceListing(dir, rel string) (*workspaceListing, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, errNotFound
	}
	target := abs
	if rel != "" {
		target = filepath.Join(abs, filepath.FromSlash(rel))
		if !pathWithinRoot(abs, target) {
			return nil, errNotFound
		}
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return nil, errNotFound
	}
	node := walkWorkspace(abs, target, workspaceListingDepth)
	if node == nil {
		return nil, errNotFound
	}
	return listingFromNode(node), nil
}

// listVolumeListing lists one directory through the os.Root jail (the EE
// volume plane). rel is the workspace-relative slash path ("" = root);
// escaping traversals and file targets fail as not-found inside the walk.
func listVolumeListing(root *os.Root, rootName, rel string) (*workspaceListing, error) {
	d := "."
	if rel != "" {
		d = filepath.FromSlash(rel)
	}
	node := walkVolumeTree(root, d, rootName, workspaceListingDepth)
	if node == nil {
		return nil, errNotFound
	}
	return listingFromNode(node), nil
}

// listingFromNode projects a walked directory node into the listing shape.
func listingFromNode(node *workspaceNode) *workspaceListing {
	children := node.Children
	if children == nil {
		children = []*workspaceNode{}
	}
	return &workspaceListing{Name: node.Name, Path: node.Path, Kind: node.Kind, Children: children}
}

// --- EE volume tree/preview (os.Root jail) ---
//
// The personal-edition walk above trusts the local user's filesystem:
// lexical paths, symlinks followed freely. Under the sandbox plane the
// workspace lives in the executor volume and the client is a remote
// tenant, so every resolution goes through an os.Root opened on the
// workspace directory — the same openat-grade containment the fsb folder
// browser uses (/api/filesystem): a symlink leading out of the workspace
// is refused by the jail, never by a string prefix.

// buildVolumeTree walks the workspace opened as root into the same bounded
// tree shape as buildWorkspaceTree. rootName is the resolved workspace
// directory's base (the root node's name/path).
func buildVolumeTree(root *os.Root, rootName string) *workspaceNode {
	return walkVolumeTree(root, ".", rootName, 0)
}

func walkVolumeTree(root *os.Root, dir, rootName string, depth int) *workspaceNode {
	info, err := root.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}
	node := &workspaceNode{
		Name: volumeNodeName(dir, rootName),
		Path: volumeNodeName(dir, rootName),
		Kind: "dir",
	}
	if depth >= workspaceMaxDepth {
		return node
	}
	f, err := root.Open(dir)
	if err != nil {
		return node
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return node
	}
	dirRank := func(e os.DirEntry) int {
		if e.IsDir() {
			return 0
		}
		return 1
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return cmp.Or(
			cmp.Compare(dirRank(a), dirRank(b)),
			cmp.Compare(a.Name(), b.Name()),
		)
	})
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || workspaceExcluded[name] {
			continue
		}
		if len(node.Children) >= workspaceMaxEntries {
			break
		}
		p := filepath.Join(dir, name)
		// Stat through the root follows in-volume links but refuses
		// escapes (and broken links): skip what the jail will not resolve.
		st, err := root.Stat(p)
		if err != nil {
			continue
		}
		if st.IsDir() {
			if child := walkVolumeTree(root, p, rootName, depth+1); child != nil {
				node.Children = append(node.Children, child)
			}
			continue
		}
		fn := &workspaceNode{Name: name, Path: filepath.ToSlash(p), Kind: "file"}
		if markdownExts[strings.ToLower(filepath.Ext(name))] {
			if b, err := readVolumeFile(root, p, workspaceMaxContent); err == nil && len(b) <= workspaceMaxContent {
				fn.Content = string(b)
			}
		}
		node.Children = append(node.Children, fn)
	}
	return node
}

// volumeNodeName is the display name of a root-relative directory ("."
// maps to the workspace's base name).
func volumeNodeName(dir, rootName string) string {
	if dir == "." {
		return rootName
	}
	return filepath.Base(dir)
}

// readVolumeFile reads one root-relative file through the jail, bounded at
// max bytes (max+1 read so an oversized file is detectable by length).
func readVolumeFile(root *os.Root, rel string, max int64) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only handle: nothing actionable
	return io.ReadAll(io.LimitReader(f, max+1))
}

// isAppPath reports whether rel (slash-separated, workspace-relative) is a
// chat-card app file: a single .html directly under .woca/apps/ — the exact
// shape the AppWrite tool confines its writes to.
func isAppPath(rel string) bool {
	rest, ok := strings.CutPrefix(filepath.ToSlash(rel), appsPreviewPrefix)
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return false
	}
	return strings.HasSuffix(rest, ".html")
}

// readVolumeWorkspaceFile is the EE preview: one file (relative to the
// workspace) loaded through the os.Root jail — traversal and escaping
// symlinks fail as not-found (no path oracle), the type/size/UTF-8 rules
// match the personal path. max bounds the read (the generic preview cap, or
// the apps cap for app files).
func readVolumeWorkspaceFile(root *os.Root, rel string, max int64) (*workspaceNode, error) {
	if max <= 0 {
		max = workspaceMaxFilePreview
	}
	if strings.TrimSpace(rel) == "" {
		return nil, errNotFound
	}
	p := filepath.FromSlash(rel)
	info, err := root.Stat(p)
	if err != nil || info.IsDir() {
		return nil, errNotFound
	}
	if !isPreviewable(info.Name()) {
		return nil, errNotPreviewable
	}
	if info.Size() > max {
		return nil, errFileTooLarge
	}
	b, err := readVolumeFile(root, p, max)
	if err != nil || int64(len(b)) > max {
		return nil, errNotFound
	}
	if !utf8.Valid(b) {
		return nil, errNotPreviewable
	}
	return &workspaceNode{
		Name:    info.Name(),
		Path:    filepath.ToSlash(rel),
		Kind:    "file",
		Content: string(b),
	}, nil
}

// previewableExts are extensions the right-sidebar preview will render (with
// syntax highlighting on the frontend). Everything else 415s.
var previewableExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".vue": true, ".svelte": true, ".json": true, ".yaml": true, ".yml": true,
	".toml": true, ".md": true, ".mdx": true, ".markdown": true,
	".txt": true, ".py": true, ".rs": true, ".rb": true, ".java": true,
	".kt": true, ".swift": true, ".c": true, ".h": true, ".cpp": true,
	".hpp": true, ".cc": true, ".cs": true, ".php": true, ".css": true,
	".scss": true, ".html": true, ".htm": true, ".xml": true, ".sql": true,
	".sh": true, ".bash": true, ".zsh": true, ".fish": true, ".lua": true,
	".proto": true, ".graphql": true, ".env": true, ".mod": true, ".sum": true,
	".lock": true, ".Makefile": true, ".mk": true, ".ini": true, ".cfg": true,
	".conf": true, ".diff": true, ".patch": true, ".dockerfile": true,
}

// isPreviewable reports whether name's extension allows a text preview.
func isPreviewable(name string) bool {
	if rest, ok := strings.CutPrefix(name, "."); ok && !strings.Contains(rest, ".") {
		// Dotfiles like .gitignore / .env-preview have no ext to check; allow
		// a small set by whole name.
		switch strings.ToLower(name) {
		case ".gitignore", ".gitattributes", ".env", ".editorconfig", ".npmrc", ".nvmrc":
			return true
		}
		return false
	}
	if strings.ToLower(filepath.Ext(name)) == "" {
		// Extensionless files (Makefile, LICENSE, Dockerfile) are text by
		// convention — readWorkspaceFile's utf8 check still rejects real
		// binary content after the bytes are in.
		return true
	}
	return previewableExts[strings.ToLower(filepath.Ext(name))]
}

// readWorkspaceFile loads one file (relative to the workdir root) for preview.
// It rejects path traversal, non-previewable types, binary content and
// oversized files. max bounds the read (the generic preview cap, or the apps
// cap for app files).
func readWorkspaceFile(root, rel string, max int64) (*workspaceNode, error) {
	if max <= 0 {
		max = workspaceMaxFilePreview
	}
	if root == "" || strings.TrimSpace(rel) == "" {
		return nil, errNotFound
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, errNotFound
	}
	p := filepath.Join(absRoot, filepath.FromSlash(rel))
	if !strings.HasPrefix(p, absRoot+string(filepath.Separator)) {
		return nil, errNotFound
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return nil, errNotFound
	}
	if !isPreviewable(info.Name()) {
		return nil, errNotPreviewable
	}
	if info.Size() > max {
		return nil, errFileTooLarge
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, errNotFound
	}
	if !utf8.Valid(b) {
		return nil, errNotPreviewable
	}
	return &workspaceNode{
		Name:    info.Name(),
		Path:    filepath.ToSlash(rel),
		Kind:    "file",
		Content: string(b),
	}, nil
}
