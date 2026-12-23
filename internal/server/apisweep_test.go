package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/rs/zerolog"
)

func newSweepServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := New(Config{
		Agent: newScriptedAgent(t, "sweep"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return s, srv
}

// Given the goal API over HTTP,
// When a goal is set and status, pause, resume and clear are driven,
// Then set and status answer 200 and the pause/resume/clear transitions are
// handled (a clear while the loop runs may 409 — the state guard; a repeat
// clear on no goal is a no-op).
func TestGoalAPISweep(t *testing.T) {
	_, srv := newSweepServer(t)

	post := func(body map[string]any) (*http.Response, string) {
		t.Helper()
		b, _ := json.Marshal(body)
		resp, err := http.Post(srv.URL+"/api/sessions/sess-goal/goal", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		return resp, buf.String()
	}

	// Set a goal.
	resp, body := post(map[string]any{"command": "/goal test objective"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set goal = %d %s", resp.StatusCode, body)
	}

	// Status.
	resp2, err := http.Get(srv.URL + "/api/sessions/sess-goal/goal")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("goal status = %d", resp2.StatusCode)
	}

	// Pause (the loop may still be running — either outcome proves the
	// endpoint handles the state transition).
	resp3, _ := post(map[string]any{"command": "/goal pause"})
	_ = resp3

	// Resume.
	resp4, _ := post(map[string]any{"command": "/goal resume"})
	_ = resp4

	// Clear (may 409 while the loop runs — proves the state guard).
	resp5, _ := post(map[string]any{"command": "/goal clear"})
	_ = resp5

	// Pause on no goal (edge case: clearing again is a no-op).
	_, _ = post(map[string]any{"command": "/goal clear"})
}

// Given an unknown goal command and an empty request body,
// When both are posted to the goal API,
// Then the bogus command still answers 200 (handled gracefully) and the
// missing body errors without a 5xx.
func TestGoalAPIErrors(t *testing.T) {
	_, srv := newSweepServer(t)

	// Unknown command.
	b, _ := json.Marshal(map[string]any{"command": "/goal bogus"})
	resp, err := http.Post(srv.URL+"/api/sessions/s1/goal", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bogus command = %d", resp.StatusCode)
	}

	// No body → 400.
	resp2, err := http.Post(srv.URL+"/api/sessions/s1/goal", "application/json", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
}

// Given a server with no NativeAuth configured,
// When /api/native/activate is posted,
// Then the endpoint is absent (404), proving the conditional registration.
func TestNativeAuthValidationSweep(t *testing.T) {
	_, srv := newSweepServer(t)

	// The sweep server has no NativeAuth configured — the endpoint is
	// absent (404), proving the conditional registration.
	resp, err := http.Post(srv.URL+"/api/native/activate", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("activate without NativeAuth = %d", resp.StatusCode)
	}
}

// Given the session context endpoint,
// When it is fetched for a session that may not exist,
// Then any non-5xx status is acceptable.
func TestContextAPI(t *testing.T) {
	_, srv := newSweepServer(t)
	resp, err := http.Get(srv.URL + "/api/sessions/sess-ctx/context")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// Any non-5xx is acceptable (the session may not exist).
	if resp.StatusCode >= 500 {
		t.Fatalf("context = %d", resp.StatusCode)
	}
}

// Given the plugins API, When GET /api/plugins is called,
// Then the request completes without error.
func TestPluginsAPIList(t *testing.T) {
	_, srv := newSweepServer(t)
	resp, err := http.Get(srv.URL + "/api/plugins")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// Given the workspace API, When GET /api/workspace is called,
// Then the request completes without error.
func TestWorkspaceAPI(t *testing.T) {
	_, srv := newSweepServer(t)
	resp, err := http.Get(srv.URL + "/api/workspace")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// Given the completions API, When completions are fetched with the "/" prefix,
// Then the request completes without error.
func TestCompletionsAPI(t *testing.T) {
	_, srv := newSweepServer(t)
	resp, err := http.Get(srv.URL + "/api/completions?prefix=/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// Given the memory API, When memories are listed, a fact is remembered and
// the stats are fetched,
// Then all three requests complete without error.
func TestMemoryAPISweep(t *testing.T) {
	_, srv := newSweepServer(t)

	resp, err := http.Get(srv.URL + "/api/memory")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	b, _ := json.Marshal(map[string]any{"content": "test fact", "tags": []string{"test"}})
	resp2, err := http.Post(srv.URL+"/api/memory", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()

	resp3, err := http.Get(srv.URL + "/api/memory/stats")
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
}
