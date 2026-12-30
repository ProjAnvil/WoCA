package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// Given slash-separated workspace-relative paths,
// When isAppPath classifies them,
// Then only single .html files directly under .woca/apps/ count —
// subdirectories, other directories, and non-html names do not.
func TestIsAppPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{".woca/apps/board.html", true},
		{".woca/apps/cost-explorer.html", true},
		{".woca/apps/sub/board.html", false},
		{".woca/other/board.html", false},
		{"apps/board.html", false},
		{".woca/apps/board.txt", false},
		{".woca/apps/", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAppPath(tc.path); got != tc.want {
			t.Errorf("isAppPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// Given a server over a workspace holding an app file,
// When the file endpoint fetches the app path,
// Then it serves the content (the chat card's fetch path works through the
// ordinary workspace endpoint).
func TestAppFileEndpointServesAppPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".woca", "apps"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".woca", "apps", "board.html"), []byte("<html>board</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir})

	resp, err := http.Get(ts.URL + "/api/workspace/file?path=.woca/apps/board.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app fetch status = %d, want 200", resp.StatusCode)
	}
	var node struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&node); err != nil {
		t.Fatal(err)
	}
	if node.Content != "<html>board</html>" {
		t.Fatalf("content = %q", node.Content)
	}
}

// Given app files that are missing, over the app cap, or not valid UTF-8,
// When the file endpoint fetches each,
// Then the failures carry the coded app identities (S-B-0301/0302/0303)
// while a non-app file over the generic cap keeps the uncoded 413.
func TestAppFileEndpointCodedErrors(t *testing.T) {
	dir := t.TempDir()
	apps := filepath.Join(dir, ".woca", "apps")
	if err := os.MkdirAll(apps, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apps, "huge.html"), make([]byte, 256*1024+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apps, "bin.html"), []byte{0xff, 0xfe, '<'}, 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir})

	fetch := func(path string) *http.Response {
		t.Helper()
		resp, err := http.Get(ts.URL + "/api/workspace/file?path=" + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	if resp := fetch(".woca/apps/absent.html"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing app status = %d, want 404", resp.StatusCode)
	} else if code := codedID(t, resp); code != "S-B-0301" {
		t.Fatalf("missing app code = %s, want S-B-0301", code)
	}

	if resp := fetch(".woca/apps/huge.html"); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized app status = %d, want 413", resp.StatusCode)
	} else if code := codedID(t, resp); code != "S-B-0302" {
		t.Fatalf("oversized app code = %s, want S-B-0302", code)
	}

	if resp := fetch(".woca/apps/bin.html"); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("binary app status = %d, want 415", resp.StatusCode)
	} else if code := codedID(t, resp); code != "S-B-0303" {
		t.Fatalf("binary app code = %s, want S-B-0303", code)
	}

	// A non-app file over the generic cap keeps the legacy uncoded error.
	if err := os.WriteFile(filepath.Join(dir, "huge.txt"), make([]byte, 256*1024+1), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(ts.URL + "/api/workspace/file?path=huge.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("generic oversized status = %d, want 413", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); strings.Contains(got, "application/json") {
		var body map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&body)
		if body["code"] != "" {
			t.Fatalf("generic oversized error is coded: %v", body)
		}
	}
}

// Given a settings store with apps-max-bytes lowered below the default,
// When an app file between the lowered cap and the generic cap is fetched,
// Then the read path enforces the setting's cap (the write side's bound is
// the same key).
func TestAppFileEndpointHonorsSettingsCap(t *testing.T) {
	dir := t.TempDir()
	apps := filepath.Join(dir, ".woca", "apps")
	if err := os.MkdirAll(apps, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apps, "mid.html"), make([]byte, 100*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := settingsstore.Open(filepath.Join(dir, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := settings.Default()
	cfg.AppsMaxBytes = 64 * 1024
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir, Settings: st})

	resp, err := http.Get(ts.URL + "/api/workspace/file?path=.woca/apps/mid.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("mid app status = %d, want 413 under the lowered cap", resp.StatusCode)
	}
	if code := codedID(t, resp); code != "S-B-0302" {
		t.Fatalf("mid app code = %s, want S-B-0302", code)
	}
}

// codedID reads the standard error envelope's code field.
func codedID(t *testing.T, resp *http.Response) string {
	t.Helper()
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	return body["code"]
}

// Given a workspace holding an app file (including one whose markup carries
// head-lookalike decoys), When the app endpoint serves it,
// Then the response ships text/html with the server-controlled policy
// header (sandbox + offline directives, immune to the markup's decoys), the
// height bootstrap appended at the very end, the app's bytes intact ahead
// of it, and no-store caching.
func TestAppEndpointServesJailedDocument(t *testing.T) {
	dir := t.TempDir()
	apps := filepath.Join(dir, ".woca", "apps")
	if err := os.MkdirAll(apps, 0o755); err != nil {
		t.Fatal(err)
	}
	// Decoys that would defeat a <meta>-in-head injection (review P0-1):
	// the policy rides the response header, so the markup cannot misplace
	// it — the test pins that the header is present regardless.
	appBody := `<!-- <head>decoy</head> --><script>var tpl="<head></head>";</script><html><head><title>t</title></head><body>CONTENT-END</body></html>`
	if err := os.WriteFile(filepath.Join(apps, "board.html"), []byte(appBody), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir})

	resp, err := http.Get(ts.URL + "/api/workspace/app?path=.woca/apps/board.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("app document status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("content type = %q", ct)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox allow-scripts") ||
		!strings.Contains(csp, "default-src 'none'") ||
		!strings.Contains(csp, "base-uri 'none'") {
		t.Fatalf("policy header = %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("nosniff missing")
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("cache control = %q", cc)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	// The app's bytes ship verbatim ahead of the appended bootstrap, which
	// closes the document — end-append, never head-hunting.
	if !strings.HasPrefix(string(body), appBody) {
		t.Fatalf("document does not lead with the app bytes: %q", body[:min(60, len(body))])
	}
	if !strings.HasSuffix(string(body), "</script>") || !strings.Contains(string(body), "woca-app-height") {
		t.Fatalf("bootstrap not appended: %q", body[len(body)-min(80, len(body)):])
	}
}

// Given the app endpoint, When a non-app path is requested (a directory, a
// nested file, another workspace file),
// Then every one refuses with the coded app-not-found identity — render
// confinement is the transport contract, not a rendering preference.
func TestAppEndpointRefusesNonAppPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".woca", "apps"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".woca", "apps", "ok.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plain.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir})

	for _, p := range []string{"plain.html", ".woca/apps/sub/deep.html", ".woca/other/x.html", ".woca/apps/notes.txt"} {
		resp, err := http.Get(ts.URL + "/api/workspace/app?path=" + url.QueryEscape(p))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("path %q status = %d, want 404", p, resp.StatusCode)
		}
		if code := codedID(t, resp); code != "S-B-0301" {
			t.Fatalf("path %q code = %s, want S-B-0301", p, code)
		}
	}
}

// Given an EE volume workspace root (the os.Root jail posture), When the
// app endpoint serves an app file, Then the confinement and the policy
// header both hold — the jail applies to the document transport exactly as
// to the JSON read path.
func TestAppEndpointServesFromVolumeWorkspace(t *testing.T) {
	vol := t.TempDir()
	s := New(Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, Logger: zerolog.Nop(), WorkDir: vol, WorkspaceRoot: vol})
	// The volume posture resolves the workspace from the session binding
	// (executor-allocated identity); the test binds one directly instead of
	// standing up the whole executor plane.
	s.sessions.setWorkspaceID("sess-vol", "ws-1")
	if err := os.MkdirAll(filepath.Join(vol, "ws-1", ".woca", "apps"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vol, "ws-1", ".woca", "apps", "board.html"), []byte("<html><body>vol</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/workspace/app?session=sess-vol&path=.woca/apps/board.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("volume app status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("policy header missing on the volume path")
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "vol") {
		t.Fatalf("body = %q", body)
	}

	// Traversal attempts stay not-found (no path oracle).
	resp2, err := http.Get(ts.URL + "/api/workspace/app?session=sess-vol&path=" + url.QueryEscape(".woca/apps/../../secret.html"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("traversal status = %d, want 404", resp2.StatusCode)
	}
}

// Given a settings store whose managed overlay carries apps-max-bytes far
// beyond the settings range (the overlay applies after Normalize, so only
// the consumer clamp bounds it), When an app file is read at both sides of
// the range ceiling, Then the cap clamps to settings.MaxAppsMaxBytes — the
// overlay value must never lift the memory bound beyond the registry range.
func TestAppReadCapClampsOverlayValue(t *testing.T) {
	dir := t.TempDir()
	apps := filepath.Join(dir, ".woca", "apps")
	if err := os.MkdirAll(apps, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apps, "mid.html"), make([]byte, 700*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(apps, "giant.html"), make([]byte, settings.MaxAppsMaxBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := settingsstore.Open(filepath.Join(dir, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	st.SetManaged(settings.Settings{AppsMaxBytes: settings.MaxAppsMaxBytes * 8})
	ts := newTestServer(t, Config{Agent: newTestAgent(t), Static: fstest.MapFS{}, WorkDir: dir, Settings: st})

	// 700 KiB reads fine under the clamped ceiling…
	resp, err := http.Get(ts.URL + "/api/workspace/file?path=.woca/apps/mid.html")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("under-ceiling read status = %d, want 200", resp.StatusCode)
	}
	// …and the over-ceiling file still refuses even though the raw overlay
	// value would allow it.
	resp2, err := http.Get(ts.URL + "/api/workspace/file?path=.woca/apps/giant.html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-ceiling read status = %d, want 413", resp2.StatusCode)
	}
	if code := codedID(t, resp2); code != "S-B-0302" {
		t.Fatalf("over-ceiling code = %s", code)
	}
}
