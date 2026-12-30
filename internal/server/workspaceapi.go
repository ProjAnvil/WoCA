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

	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/platform/httpx"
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
// right-sidebar preview (bounded, text files only) and the chat card's app
// state fetch. App files under .woca/apps/ read with the apps-max-bytes cap
// and fail with the coded app identities; every other path keeps the generic
// preview cap and the uncoded errors.
func (s *Server) handleWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	dir, err := s.workspaceForRequest(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	rel := r.URL.Query().Get("path")
	app := isAppPath(rel)
	node, err := s.workspaceFile(dir, rel)
	if err != nil {
		if app {
			// App read failures carry the coded identities the card maps
			// to copy: missing (404), over the app cap (413), unreadable
			// bytes (415). Any other failure on an app path reads as
			// missing from the viewer's side.
			switch err {
			case errFileTooLarge:
				httpx.WriteCodedMsg(w, http.StatusRequestEntityTooLarge, httpx.SegBusiness, httpx.CodeAppTooLarge, err.Error())
			case errNotPreviewable:
				httpx.WriteCodedMsg(w, http.StatusUnsupportedMediaType, httpx.SegBusiness, httpx.CodeAppUnreadable, err.Error())
			default:
				httpx.WriteCodedMsg(w, http.StatusNotFound, httpx.SegBusiness, httpx.CodeAppNotFound, err.Error())
			}
			return
		}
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
// escaping symlinks fail as not-found. App files under .woca/apps/ read
// with the apps-max-bytes setting as their cap (restart-class like the
// write side's toolset gate; the loader normalizes the value). The managed
// overlay applies after Normalize, so the value is clamped here to the
// settings range — an out-of-range overlay must never lift the memory
// bound the cap exists to guarantee.
func (s *Server) workspaceFile(dir, rel string) (*workspaceNode, error) {
	max := int64(workspaceMaxFilePreview)
	if isAppPath(rel) {
		n := settings.DefaultAppsMaxBytes
		if s.settings != nil {
			if v := s.settings.Load().AppsMaxBytes; v > 0 {
				n = v
			}
		}
		if n < settings.MinAppsMaxBytes {
			n = settings.MinAppsMaxBytes
		}
		if n > settings.MaxAppsMaxBytes {
			n = settings.MaxAppsMaxBytes
		}
		max = int64(n)
	}
	if s.workspaceRoot == "" {
		return readWorkspaceFile(dir, rel, max)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errNotFound
	}
	defer func() { _ = root.Close() }()
	return readVolumeWorkspaceFile(root, rel, max)
}

// appFrameCSP is the content policy the app frame's document ships as a
// RESPONSE HEADER: fully offline (no network egress, not even via URL
// query), inline script/style only, data: images. The sandbox directive
// jails the document even when the URL is opened directly in a tab — the
// header is server-controlled, so adversarial markup inside the app cannot
// displace or defeat it (the reason the policy does not ride a <meta> in
// the app's own markup). base-uri/form-action 'none' are defense in depth
// against relative-URL tricks; self-navigation to external sites remains
// the documented residual (no shipped browser honors navigate-to).
const appFrameCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
	"img-src data:; base-uri 'none'; form-action 'none'; sandbox allow-scripts"

// appFrameBootstrap is appended to the END of the served document: it
// reports the rendered height to the embedding window (rAF on load and on
// ResizeObserver changes) so the chat card can size itself. The host
// validates by sender identity only — postMessage's source is the
// browser-set window reference, which no frame can forge — so no token
// rides the wire. End-append needs no head-hunting: a trailing script
// executes after the app's DOM regardless of what the markup above looks
// like, and a markup lookalike can at worst swallow the report (a UX
// degradation), never the policy.
const appFrameBootstrap = `<script>(function () {
  function post() {
    var h = Math.max(
      document.documentElement ? document.documentElement.scrollHeight : 0,
      document.body ? document.body.scrollHeight : 0
    );
    try {
      parent.postMessage({ type: 'woca-app-height', height: h }, '*');
    } catch (e) {}
  }
  function send() {
    if (window.requestAnimationFrame) window.requestAnimationFrame(post);
    else post();
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', send);
  } else {
    send();
  }
  window.addEventListener('load', send);
  if (typeof ResizeObserver !== 'undefined' && document.documentElement) {
    new ResizeObserver(send).observe(document.documentElement);
  }
})();</script>`

// handleWorkspaceApp serves one app file as the chat card's frame document.
// It shares the file read path (confinement, cap, coded errors) but ships
// the raw bytes as text/html under the server-controlled policy header
// above, with the height bootstrap appended. The card fetches the JSON
// endpoint first for its error/size state and only then points the frame
// here, so the error bodies below normally surface only on a race between
// the two reads.
func (s *Server) handleWorkspaceApp(w http.ResponseWriter, r *http.Request) {
	dir, err := s.workspaceForRequest(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	rel := r.URL.Query().Get("path")
	if !isAppPath(rel) {
		// Render confinement is the transport contract: only single .html
		// files directly under .woca/apps/ are ever served as documents.
		httpx.WriteCodedMsg(w, http.StatusNotFound, httpx.SegBusiness, httpx.CodeAppNotFound, "not an app path")
		return
	}
	node, err := s.workspaceFile(dir, rel)
	if err != nil {
		switch err {
		case errFileTooLarge:
			httpx.WriteCodedMsg(w, http.StatusRequestEntityTooLarge, httpx.SegBusiness, httpx.CodeAppTooLarge, err.Error())
		case errNotPreviewable:
			httpx.WriteCodedMsg(w, http.StatusUnsupportedMediaType, httpx.SegBusiness, httpx.CodeAppUnreadable, err.Error())
		default:
			httpx.WriteCodedMsg(w, http.StatusNotFound, httpx.SegBusiness, httpx.CodeAppNotFound, err.Error())
		}
		return
	}
	// The document must never come from a cached copy: apps are mutable
	// (same slug rewrites), and a stale frame would show a previous round.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", appFrameCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(node.Content))
	_, _ = w.Write([]byte(appFrameBootstrap))
}
