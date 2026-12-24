// servicefile.go serves the sandbox file endpoints (read/stat/write/
// mkdir/glob/grep and the archive import/export pair), all routed through
// the Backend's path-mapping primitives so no host path ever crosses the
// wire. Lifecycle and exec endpoints live in service.go/serviceexec.go.
package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
)

// copyOutHeader streams CopyOut(p) just far enough to return the first
// tar entry's header, with the reader positioned at that entry's data.
// The returned close function is always non-nil (a no-op on error), so
// callers may defer it unconditionally; they read at most what they need,
// which is what bounds memory on the file surface.
func copyOutHeader(ctx context.Context, c Container, p string) (*tar.Header, *tar.Reader, func(), error) {
	rc, err := c.CopyOut(ctx, p)
	if err != nil {
		return nil, nil, func() {}, err
	}
	closeFn := func() { _ = rc.Close() }
	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil {
		closeFn()
		return nil, nil, func() {}, fmt.Errorf("copy out %s: no entry: %w", p, err)
	}
	return hdr, tr, closeFn, nil
}

// fileTooLarge writes the 413 error body naming the offending file and the
// configured cap.
func (s *Service) fileTooLarge(w http.ResponseWriter, p string, size int64) {
	writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(
		"%s: %d bytes exceeds the %d-byte per-file cap", p, size, s.cfg.MaxFileBytes))
}

func (s *Service) handleRead(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if !absolutePath(w, p) {
		return
	}
	hdr, tr, closeFn, err := copyOutHeader(r.Context(), sbx.container, p)
	defer closeFn()
	if err != nil {
		writeCopyOutErr(w, err, "read")
		return
	}
	if hdr.Typeflag == tar.TypeDir {
		writeErr(w, http.StatusBadRequest, "path "+p+" is a directory")
		return
	}
	// The entry size is known from the header: refuse over-cap files
	// before any of their bytes are read.
	if hdr.Size > s.cfg.MaxFileBytes {
		s.fileTooLarge(w, p, hdr.Size)
		return
	}
	data, err := io.ReadAll(io.LimitReader(tr, s.cfg.MaxFileBytes+1))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "read: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": base64.StdEncoding.EncodeToString(data)})
}

func (s *Service) handleStat(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if !absolutePath(w, p) {
		return
	}
	// Metadata only: the header is read, the entry data never is.
	hdr, _, closeFn, err := copyOutHeader(r.Context(), sbx.container, p)
	defer closeFn()
	if err != nil {
		writeCopyOutErr(w, err, "stat")
		return
	}
	if hdr.Typeflag != tar.TypeDir && hdr.Size > s.cfg.MaxFileBytes {
		s.fileTooLarge(w, p, hdr.Size)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     hdr.Mode,
		"size":     hdr.Size,
		"mtime_ms": hdr.ModTime.UnixMilli(),
		"is_dir":   hdr.Typeflag == tar.TypeDir,
	})
}

func (s *Service) handleWrite(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Mode    int64  `json:"mode"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !absolutePath(w, body.Path) {
		return
	}
	data, err := base64.StdEncoding.DecodeString(body.Content)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "content not base64")
		return
	}
	clean := path.Clean(body.Path)
	base := path.Base(clean)
	if base == "/" || base == "." {
		writeErr(w, http.StatusBadRequest, "path "+body.Path+" does not name a file")
		return
	}
	mode := body.Mode
	if mode == 0 {
		mode = 0o644 // §3.8: omitted/0 → backend default; pick it here
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: base, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		writeErr(w, http.StatusInternalServerError, "build archive: "+err.Error())
		return
	}
	if _, err := tw.Write(data); err != nil {
		writeErr(w, http.StatusInternalServerError, "build archive: "+err.Error())
		return
	}
	if err := tw.Close(); err != nil {
		writeErr(w, http.StatusInternalServerError, "build archive: "+err.Error())
		return
	}
	// CopyIn creates missing parent directories for entries.
	if err := sbx.container.CopyIn(r.Context(), path.Dir(clean), &buf); err != nil {
		writeErr(w, http.StatusInternalServerError, "write "+body.Path+": "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleMkdir(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !absolutePath(w, body.Path) {
		return
	}
	clean := path.Clean(body.Path)
	base := path.Base(clean)
	if base == "/" || base == "." {
		writeErr(w, http.StatusBadRequest, "path "+body.Path+" does not name a directory")
		return
	}
	// A directory tar entry expands with MkdirAll semantics on both sides
	// of the Backend interface (missing parents are created).
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: base, Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
		writeErr(w, http.StatusInternalServerError, "build archive: "+err.Error())
		return
	}
	if err := tw.Close(); err != nil {
		writeErr(w, http.StatusInternalServerError, "build archive: "+err.Error())
		return
	}
	if err := sbx.container.CopyIn(r.Context(), path.Dir(clean), &buf); err != nil {
		writeErr(w, http.StatusInternalServerError, "mkdir "+body.Path+": "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// globRoot extracts a glob pattern's literal directory prefix — the
// shallowest directory that can contain any match (e.g. "/w/*/x" → "/w").
func globRoot(pattern string) string {
	for i := range len(pattern) {
		switch pattern[i] {
		case '*', '?', '[':
			return path.Clean(pattern[:i])
		}
	}
	return path.Clean(pattern)
}

func (s *Service) handleGlob(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pattern string `json:"pattern"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	matches := []string{}
	if body.Pattern == "" {
		writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
		return
	}
	// Enumerate the subtree under the pattern's literal prefix and match
	// with Go path.Match shape (§3.11). A missing root matches nothing.
	root := globRoot(body.Pattern)
	rc, err := sbx.container.CopyOut(r.Context(), root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
			return
		}
		writeErr(w, http.StatusInternalServerError, "glob: "+err.Error())
		return
	}
	defer func() { _ = rc.Close() }()

	top := path.Base(path.Clean("/" + root))
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "glob: read tree: "+err.Error())
			return
		}
		name := path.Clean(hdr.Name)
		candidate := root // the copied path itself
		if name != top {
			candidate = path.Join(root, strings.TrimPrefix(name, top+"/"))
		}
		if ok, _ := path.Match(body.Pattern, candidate); ok {
			matches = append(matches, candidate)
		}
	}
	slices.Sort(matches)
	writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
}

func (s *Service) handleGrep(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Root       string `json:"root"`
		Pattern    string `json:"pattern"`
		MaxMatches int    `json:"max_matches"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !absolutePath(w, body.Root) {
		return
	}
	re, err := regexp.Compile(body.Pattern)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad pattern: "+err.Error())
		return
	}
	if body.MaxMatches <= 0 {
		body.MaxMatches = 200 // the standard client always sends 200 (§3.12)
	}

	rc, err := sbx.container.CopyOut(r.Context(), body.Root)
	if err != nil {
		writeCopyOutErr(w, err, "grep")
		return
	}
	defer func() { _ = rc.Close() }()

	type match struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	matches := make([]match, 0, body.MaxMatches)
	top := path.Base(path.Clean(body.Root))
	tr := tar.NewReader(rc)
	for len(matches) < body.MaxMatches {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "grep: read tree: "+err.Error())
			return
		}
		if hdr.Typeflag != tar.TypeReg {
			continue // directories and symlinks carry no lines (§3.12)
		}
		name := path.Clean(hdr.Name)
		rel := strings.TrimPrefix(name, top+"/")
		if rel == name || hiddenSegments(rel) {
			continue
		}
		// Refuse over-cap files from the header size — before reading a
		// single byte of the entry.
		if hdr.Size > s.cfg.MaxFileBytes {
			s.fileTooLarge(w, body.Root+"/"+rel, hdr.Size)
			return
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "grep: read file: "+err.Error())
			return
		}
		for i, line := range strings.Split(string(data), "\n") {
			if len(matches) >= body.MaxMatches {
				break
			}
			if re.MatchString(line) {
				matches = append(matches, match{
					Path: body.Root + "/" + rel,
					Line: i + 1,
					Text: base64.StdEncoding.EncodeToString([]byte(line)),
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
}

// hiddenSegments reports whether any path segment starts with "." — the
// contract's hidden-directory skip, applied below the grep root.
func hiddenSegments(rel string) bool {
	for seg := range strings.SplitSeq(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func writeCopyOutErr(w http.ResponseWriter, err error, op string) {
	if errors.Is(err, fs.ErrNotExist) {
		writeErr(w, http.StatusNotFound, op+": no such path")
		return
	}
	writeErr(w, http.StatusInternalServerError, op+": "+err.Error())
}

// handlePutArchive is the user-initiated manual import (CONTRACT.md
// §3.13): the only endpoint that writes the volume directly. With a store
// configured the body passes through GuardImport — the streaming channel
// checks (workspace-relative entries only, no escaping symlinks, payload
// bounded by sandbox-archive-max-bytes) — before CopyIn unpacks it into
// /workspace; a violation answers 400, an over-cap stream 413.
func (s *Service) handlePutArchive(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	var body io.Reader = r.Body
	if s.cfg.Store != nil {
		body = s.cfg.Store.GuardImport(r.Body)
	}
	// CopyIn accepts plain and gzipped tars; garbage is its error to report.
	if err := sbx.container.CopyIn(r.Context(), sandboxWorkspacePath, body); err != nil {
		if errors.Is(err, ErrWorkspaceTooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "archive: "+err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "archive: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleGetArchive(sbx *sandbox, w http.ResponseWriter, r *http.Request) {
	rc, err := sbx.container.CopyOut(r.Context(), sandboxWorkspacePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			rc = io.NopCloser(bytes.NewReader(nil)) // empty workspace = empty archive
		} else {
			writeErr(w, http.StatusInternalServerError, "archive: "+err.Error())
			return
		}
	}
	defer func() { _ = rc.Close() }()
	w.Header().Set("Content-Type", "application/gzip")
	zw := gzip.NewWriter(w)
	// CopyOut names entries under the copied path's base name (Docker
	// archive convention); the contract (§4) wants entries relative to the
	// workspace root, so re-root the stream while copying.
	top := path.Base(sandboxWorkspacePath)
	tr := tar.NewReader(rc)
	tw := tar.NewWriter(zw)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			s.log.Error().Err(err).Str("sandbox", sbx.id).Msg("archive stream failed")
			return
		}
		name := path.Clean(hdr.Name)
		if name == top {
			continue
		}
		rel := strings.TrimPrefix(name, top+"/")
		if rel == "" {
			continue
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			return
		}
		if hdr.Size > 0 {
			if _, err := io.Copy(tw, tr); err != nil {
				return
			}
		}
	}
	_ = tw.Close()
	_ = zw.Close()
}
