package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/cronexpr"
	"github.com/projanvil/woca/internal/scheduled"
	"github.com/projanvil/woca/internal/wocadb"
)

type scheduledEnv struct {
	s   *Server
	ts  *httptest.Server
	svc *scheduled.Service
}

func newScheduledEnv(t *testing.T) *scheduledEnv {
	t.Helper()
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := scheduled.NewService(scheduled.NewWocadbBackend(db), "test-loop", nil)
	s := New(Config{Agent: newTestAgent(t), Scheduled: svc, SessionDir: t.TempDir()})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return &scheduledEnv{s: s, ts: ts, svc: svc}
}

func doJSON(t *testing.T, method, url string, body any) *http.Response {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func decodeInto(t *testing.T, resp *http.Response, into any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		t.Fatalf("decode %s: %v", resp.Status, err)
	}
}

// createSessionWith creates a session and returns its id.
func createSessionWith(t *testing.T, env *scheduledEnv) string {
	t.Helper()
	resp := doJSON(t, http.MethodPost, env.ts.URL+"/api/sessions", map[string]string{})
	var body struct {
		SessionID string `json:"session_id"`
	}
	decodeInto(t, resp, &body)
	if body.SessionID == "" {
		t.Fatalf("create session = %d with no id", resp.StatusCode)
	}
	return body.SessionID
}

// Given a server built without a scheduled service,
// When GET /api/scheduled is served,
// Then it answers 501 Not Implemented.
func TestScheduledAPIWithoutServiceAnswers501(t *testing.T) {
	s := New(Config{Agent: newTestAgent(t)})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	resp, err := http.Get(ts.URL + "/api/scheduled")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("GET /api/scheduled without service = %d, want 501", resp.StatusCode)
	}
}

// Given a session and the scheduled-task API,
// When list, create (valid, unknown-session, bad spec), patch, toggle and
// delete are driven,
// Then the list starts empty, the invalid creates are 400, a valid cron
// create lands 201 enabled with a next fire, patch reschedules and the
// enabled toggle pauses, delete is 204 and a repeat delete is 404.
func TestScheduledTaskCRUDViaAPI(t *testing.T) {
	env := newScheduledEnv(t)
	sid := createSessionWith(t, env)

	// Empty list to start.
	var list struct {
		Tasks []scheduledTaskDTO `json:"tasks"`
	}
	decodeInto(t, doJSON(t, http.MethodGet, env.ts.URL+"/api/scheduled", nil), &list)
	if len(list.Tasks) != 0 {
		t.Fatalf("initial list = %d tasks, want 0", len(list.Tasks))
	}

	// Unknown sessions and invalid specs are rejected.
	if r := doJSON(t, http.MethodPost, env.ts.URL+"/api/scheduled", map[string]any{
		"session_id": "missing", "prompt": "p", "spec": "* * * * *",
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("create for unknown session = %d, want 400", r.StatusCode)
	}
	if r := doJSON(t, http.MethodPost, env.ts.URL+"/api/scheduled", map[string]any{
		"session_id": sid, "prompt": "p", "spec": "99 * * * *",
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("create with bad spec = %d, want 400", r.StatusCode)
	}

	// Create a cron task; due_at alone creates a one-shot.
	created := doJSON(t, http.MethodPost, env.ts.URL+"/api/scheduled", map[string]any{
		"session_id": sid, "name": "nightly", "prompt": "run checks", "spec": "0 2 * * *",
	})
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", created.StatusCode)
	}
	var createBody struct {
		Task scheduledTaskDTO `json:"task"`
	}
	decodeInto(t, created, &createBody)
	task := createBody.Task
	if task.ID == "" || !task.Enabled || task.NextFireAt == "" {
		t.Fatalf("created task = %+v", task)
	}

	// Patch reschedules; the schedule-only enabled form toggles.
	patched := doJSON(t, http.MethodPatch, env.ts.URL+"/api/scheduled/"+task.ID, map[string]any{"spec": "30 3 * * *"})
	if patched.StatusCode != http.StatusOK {
		t.Fatalf("patch = %d", patched.StatusCode)
	}
	var patchBody struct {
		Task scheduledTaskDTO `json:"task"`
	}
	decodeInto(t, patched, &patchBody)
	if patchBody.Task.Spec != "30 3 * * *" {
		t.Fatalf("patched spec = %q", patchBody.Task.Spec)
	}
	toggled := doJSON(t, http.MethodPatch, env.ts.URL+"/api/scheduled/"+task.ID, map[string]any{"enabled": false})
	if toggled.StatusCode != http.StatusOK {
		t.Fatalf("toggle = %d", toggled.StatusCode)
	}
	decodeInto(t, toggled, &patchBody)
	if patchBody.Task.Enabled {
		t.Fatal("task should be paused")
	}

	// Delete removes it; a second delete is 404.
	if r := doJSON(t, http.MethodDelete, env.ts.URL+"/api/scheduled/"+task.ID, nil); r.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", r.StatusCode)
	}
	if r := doJSON(t, http.MethodDelete, env.ts.URL+"/api/scheduled/"+task.ID, nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", r.StatusCode)
	}
}

// Given a past-due one-shot task (due_at alone creates @once) and a second
// one whose session is deleted before its pass,
// When FireDue runs for each,
// Then the first delivers one queued notification the wake driver drains,
// and lands disabled with the fire recorded; the orphan delivers nothing
// and disables itself.
func TestScheduledFireQueuesNotificationAndDisablesOnSessionGone(t *testing.T) {
	env := newScheduledEnv(t)
	sid := createSessionWith(t, env)

	// A one-shot task due in the past fires on the next pass.
	due := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	created := doJSON(t, http.MethodPost, env.ts.URL+"/api/scheduled", map[string]any{
		"session_id": sid, "prompt": "one shot", "due_at": due,
	})
	var createBody struct {
		Task scheduledTaskDTO `json:"task"`
	}
	decodeInto(t, created, &createBody)
	if createBody.Task.Spec != cronexpr.SpecOnce {
		t.Fatalf("spec = %q, want %q", createBody.Task.Spec, cronexpr.SpecOnce)
	}

	if n, err := env.svc.FireDue(t.Context()); err != nil || n != 1 {
		t.Fatalf("FireDue = %d err=%v, want 1 delivery", n, err)
	}
	// The delivery is a queued notification; the idle session's wake driver
	// drains it asynchronously (auto-wake defaults on).
	deadline := time.Now().Add(5 * time.Second)
	for env.s.agent.WakeableCountFor(sid) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := env.s.agent.WakeableCountFor(sid); got != 0 {
		t.Fatalf("notification still queued (%d); wake driver did not drain", got)
	}
	// The one-shot is disabled with the fire recorded.
	task, err := env.svc.Get(t.Context(), createBody.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Enabled || task.LastFiredAt.IsZero() {
		t.Fatalf("@once after fire = %+v, want disabled with fire recorded", task)
	}

	// A task whose session is deleted disables itself on its next pass.
	due2 := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	second := doJSON(t, http.MethodPost, env.ts.URL+"/api/scheduled", map[string]any{
		"session_id": sid, "prompt": "orphan", "due_at": due2,
	})
	var secondBody struct {
		Task scheduledTaskDTO `json:"task"`
	}
	decodeInto(t, second, &secondBody)
	if r := doJSON(t, http.MethodDelete, env.ts.URL+"/api/sessions/"+sid, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("delete session = %d", r.StatusCode)
	}
	if n, err := env.svc.FireDue(t.Context()); err != nil || n != 0 {
		t.Fatalf("FireDue for deleted session = %d err=%v, want 0 deliveries", n, err)
	}
	task2, err := env.svc.Get(t.Context(), secondBody.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if task2.Enabled {
		t.Fatalf("orphan task = %+v, want disabled", task2)
	}
}
