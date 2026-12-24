// workspaceapi.go serves the workspace file surface of the HTTP API: the
// full-tree endpoint, the lazy per-directory listing (GET /api/workspace/children)
// and the file preview. The tree and listing logic itself lives in
// workspace.go; the session CRUD handlers live in sessions.go.

package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	dir, err := s.workspaceForRequest(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.workspaceTree(dir))
}

// workspaceTree builds the file tree for a request-resolved workspace: the
// personal edition walks lexically (loopback trust, unchanged); the EE
// volume walks through an os.Root opened on the workspace, so a symlink
// cannot lead the walk out of it (openroot-grade jail, aligned with the
// fsb folder browser).
func (s *Server) workspaceTree(dir string) *workspaceNode {
	if s.workspaceRoot == "" {
		return buildWorkspaceTree(dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	return buildVolumeTree(root, filepath.Base(dir))
}

// expandHomePath resolves a leading ~ or ~/ so workspaces typed as shorthand
// in the UI persist (and group) by their absolute path.
func expandHomePath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// handleWorkspaceChildren serves GET /api/workspace/children: one
// directory's immediate children for the lazy file tree. path is the
// workspace-relative slash path ("" = the workspace root).
func (s *Server) handleWorkspaceChildren(w http.ResponseWriter, r *http.Request) {
	dir, err := s.workspaceForRequest(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	listing, err := s.workspaceListing(dir, r.URL.Query().Get("path"))
	if err != nil || listing == nil {
		writeError(w, http.StatusNotFound, errNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, listing)
}

// workspaceListing lists one directory in a request-resolved workspace:
// the personal edition walks lexically (loopback trust); the EE volume
// walks through an os.Root jail — the same split as workspaceTree and
// workspaceFile above.
func (s *Server) workspaceListing(dir, rel string) (*workspaceListing, error) {
	if s.workspaceRoot == "" {
		return listWorkspaceListing(dir, rel)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errNotFound
	}
	defer func() { _ = root.Close() }()
	return listVolumeListing(root, filepath.Base(dir), rel)
}

// workspaceForRequest resolves the directory a workspace-scoped request
// targets. Personal edition (no WorkspaceRoot): the session workspace the
// client passes as ?workspace=, else the server's startup directory — the
// behavior that keeps the file sidebar in sync with the selected session's
// project in multi-workspace serve mode, unchanged. EE (WorkspaceRoot set):
// the request must name a session (?session= or ?session_id=) whose index
// meta carries a bound sandbox workspace identity, and the resolved
// directory is <WorkspaceRoot>/<id>, always inside the volume. Anything
// else is an error — a remote tenant must never reach host paths.
func (s *Server) workspaceForRequest(r *http.Request) (string, error) {
	if s.workspaceRoot == "" {
		if ws := r.URL.Query().Get("workspace"); ws != "" {
			return ws, nil
		}
		return s.workdir, nil
	}
	sid := r.URL.Query().Get("session")
	if sid == "" {
		sid = r.URL.Query().Get("session_id")
	}
	wsID := ""
	if sid != "" {
		wsID = s.sessions.workspaceIDOf(sid)
	}
	if wsID == "" {
		return "", errNoBoundWorkspace
	}
	p := filepath.Join(s.workspaceRoot, wsID)
	// Defense in depth: the identity is store-minted, but a corrupted or
	// hand-edited value carrying separators must never traverse out of the
	// volume root.
	if !pathWithinRoot(s.workspaceRoot, p) {
		return "", errOutsideVolumeRoot
	}
	return p, nil
}

// pathWithinRoot reports whether p is root or inside it (both made
// absolute; lexical containment).
func pathWithinRoot(root, p string) bool {
	absRoot, err1 := filepath.Abs(root)
	absP, err2 := filepath.Abs(p)
	if err1 != nil || err2 != nil {
		return false
	}
	return absP == absRoot || strings.HasPrefix(absP, absRoot+string(filepath.Separator))
}

// handleWorkspaceFile returns a single workspace file's content for the
// right-sidebar preview (bounded, text files only).
func (s *Server) handleWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	dir, err := s.workspaceForRequest(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	node, err := s.workspaceFile(dir, r.URL.Query().Get("path"))
	if err != nil {
		var status int
		switch err {
		case errNotPreviewable:
			status = http.StatusUnsupportedMediaType
		case errFileTooLarge:
			status = http.StatusRequestEntityTooLarge
		default:
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, node)
}

// workspaceFile loads one file for preview from a request-resolved
// workspace: the personal edition reads lexically (loopback trust,
// unchanged); the EE volume reads through an os.Root jail — traversal and
// escaping symlinks fail as not-found.
func (s *Server) workspaceFile(dir, rel string) (*workspaceNode, error) {
	if s.workspaceRoot == "" {
		return readWorkspaceFile(dir, rel)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errNotFound
	}
	defer func() { _ = root.Close() }()
	return readVolumeWorkspaceFile(root, rel)
}
