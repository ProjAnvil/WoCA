package scv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// fakeServe is a minimal `scv serve`: enough of /api/v1 to exercise the
// client's wire contract, including the SSE event stream.
type fakeServe struct {
	mu     sync.Mutex
	job    Status
	events []Event
	model  ModelConfig
	// runs records every decoded RunRequest body.
	runs []RunRequest
	// failPOSTRuns makes POST /api/v1/runs answer the error envelope.
	failPOSTRuns bool
}

func (f *fakeServe) setJob(st Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.job = st
}

func (f *fakeServe) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, code int, errCode string) {
		write(w, code, map[string]any{"error": map[string]any{"code": errCode, "message": "boom"}})
	}

	mux.HandleFunc("GET /api/v1/healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"status": "ok", "home": "/home/scv"})
	})
	mux.HandleFunc("GET /api/v1/env", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"scv_home": "/home/scv", "git": true})
	})
	mux.HandleFunc("GET /api/v1/model", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"provider": "anthropic", "model": "claude-x", "api_key": "file:/home/scv/.scv_api_key"})
	})
	mux.HandleFunc("PUT /api/v1/model", func(w http.ResponseWriter, r *http.Request) {
		var in ModelConfig
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.model = in
		f.mu.Unlock()
		write(w, http.StatusOK, map[string]any{"provider": in.Provider, "model": in.Model})
	})
	mux.HandleFunc("POST /api/v1/model/test", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"status": "ok", "reply": "pong"})
	})
	mux.HandleFunc("POST /api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		failAll := f.failPOSTRuns
		f.mu.Unlock()
		if failAll {
			fail(w, http.StatusInternalServerError, "RUN_START")
			return
		}
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		// The service decodes its own tag-less struct: the wire keys are
		// the Go field names. Anything else never reaches the run.
		var req RunRequest
		b, _ := json.Marshal(raw)
		_ = json.Unmarshal(b, &req)
		if req.Source == "" {
			fail(w, http.StatusBadRequest, "MISSING_SOURCE")
			return
		}
		f.mu.Lock()
		f.runs = append(f.runs, req)
		f.mu.Unlock()
		write(w, http.StatusAccepted, map[string]any{"job_id": "j_abc123", "resumed_from": ""})
	})
	mux.HandleFunc("GET /api/v1/jobs", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		write(w, http.StatusOK, map[string]any{"jobs": []Status{f.job}})
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.PathValue("id") != "j_abc123" {
			fail(w, http.StatusNotFound, "JOB_NOT_FOUND")
			return
		}
		write(w, http.StatusOK, f.job)
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}/progress", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.PathValue("id") != "j_abc123" {
			fail(w, http.StatusNotFound, "JOB_NOT_FOUND")
			return
		}
		write(w, http.StatusOK, Progress{
			JobID: "j_abc123", State: f.job.State, Stage: f.job.Stage,
			StageCount: 9, Percent: 42, Estimated: true,
			DoneDocs: 1, TotalDocs: 4, UpdatedAt: time.Now(),
		})
	})
	mux.HandleFunc("GET /api/v1/jobs/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "j_abc123" {
			fail(w, http.StatusNotFound, "JOB_NOT_FOUND")
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, ev := range f.events {
			if ev.Seq <= intFromQuery(r, "since") {
				continue
			}
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
		// The real service closes the stream once the job is terminal.
		if IsTerminal(f.job.State) {
			return
		}
		fmt.Fprintf(w, "event: error\ndata: %q\n\n", "job not terminal in fake")
		flusher.Flush()
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "j_abc123" {
			fail(w, http.StatusConflict, "JOB_NOT_CANCELLABLE")
			return
		}
		write(w, http.StatusOK, map[string]any{"state": "cancelled", "cancelled": true})
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "j_abc123" {
			fail(w, http.StatusBadRequest, "RESUME_FAILED")
			return
		}
		write(w, http.StatusAccepted, map[string]any{"job_id": "j_def456", "resumed_from": "j_abc123"})
	})
	return mux
}

func intFromQuery(r *http.Request, key string) int {
	n := 0
	fmt.Sscanf(r.URL.Query().Get(key), "%d", &n)
	return n
}

func newTestClient(t *testing.T, f *fakeServe) *Client {
	t.Helper()
	c, err := Remote(RemoteConfig{Endpoint: httptest.NewServer(f.handler(t)).URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Given Remote configs with an empty and a malformed endpoint, When each
// builds, Then both are rejected with errors.
func TestRemoteValidation(t *testing.T) {
	if _, err := Remote(RemoteConfig{}); err == nil {
		t.Fatal("empty endpoint accepted")
	}
	if _, err := Remote(RemoteConfig{Endpoint: "not a url"}); err == nil {
		t.Fatal("malformed endpoint accepted")
	}
}

// Given a fake scv serve answering the /api/v1 surface, When the client
// calls every route — health, env, run, job, progress, list, cancel,
// resume, model get/set/test — Then each response decodes per the wire
// contract: RunRequest keys are the Go field names with Source mandatory,
// an unknown job yields a 404 *APIError with code JOB_NOT_FOUND, and the
// set-model call reaches the server with the new config.
func TestRemoteWireContract(t *testing.T) {
	f := &fakeServe{}
	f.setJob(Status{JobID: "j_abc123", State: StateAnalyzing, Stage: "analyzing"})
	c := newTestClient(t, f)
	ctx := t.Context()

	if h, err := c.Health(ctx); err != nil || h.Status != "ok" || h.Home != "/home/scv" {
		t.Fatalf("health = %+v %v", h, err)
	}
	if env, err := c.Env(ctx); err != nil || env["scv_home"] != "/home/scv" {
		t.Fatalf("env = %v %v", env, err)
	}

	// RunRequest wire keys are the Go field names (the service decodes a
	// tag-less struct); Source is mandatory.
	start, err := c.Run(ctx, RunRequest{
		Source: "/repo", Project: "demo", Lang: "en",
		SkipUnchanged: true, AllowDegraded: true, Force: true,
	})
	if err != nil || start.JobID != "j_abc123" || start.ResumedFrom != "" {
		t.Fatalf("run = %+v %v", start, err)
	}
	f.mu.Lock()
	runs := append([]RunRequest(nil), f.runs...)
	f.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("runs recorded = %d", len(runs))
	}
	got := runs[0]
	if got.Source != "/repo" || got.Project != "demo" || got.Lang != "en" ||
		!got.SkipUnchanged || !got.AllowDegraded || !got.Force {
		t.Fatalf("RunRequest roundtrip = %+v", got)
	}
	if _, err := c.Run(ctx, RunRequest{}); err == nil {
		t.Fatal("missing source accepted by roundtrip")
	}

	st, err := c.Job(ctx, "j_abc123")
	if err != nil || st.JobID != "j_abc123" || st.State != StateAnalyzing {
		t.Fatalf("job = %+v %v", st, err)
	}
	if _, err := c.Job(ctx, "j_nope"); err == nil {
		t.Fatal("unknown job accepted")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.StatusCode != 404 || apiErr.Code != "JOB_NOT_FOUND" {
		t.Fatalf("unknown job error = %+v", err)
	}

	p, err := c.Progress(ctx, "j_abc123")
	if err != nil || p.JobID != "j_abc123" || p.Percent != 42 || p.TotalDocs != 4 {
		t.Fatalf("progress = %+v %v", p, err)
	}

	jobs, err := c.ListJobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].State != StateAnalyzing {
		t.Fatalf("jobs = %+v %v", jobs, err)
	}

	state, err := c.Cancel(ctx, "j_abc123")
	if err != nil || state != "cancelled" {
		t.Fatalf("cancel = %q %v", state, err)
	}
	res, err := c.Resume(ctx, "j_abc123")
	if err != nil || res.JobID != "j_def456" || res.ResumedFrom != "j_abc123" {
		t.Fatalf("resume = %+v %v", res, err)
	}

	m, err := c.Model(ctx)
	if err != nil || m.Provider != "anthropic" {
		t.Fatalf("model = %+v %v", m, err)
	}
	if _, err := c.SetModel(ctx, ModelConfig{Provider: "openai", Model: "gpt-x", APIKey: "k"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	model := f.model
	f.mu.Unlock()
	if model.Provider != "openai" || model.APIKey != "k" {
		t.Fatalf("set model = %+v", model)
	}
	if reply, err := c.TestModel(ctx); err != nil || reply != "pong" {
		t.Fatalf("test model = %q %v", reply, err)
	}
}

// Given a server answering POST /api/v1/runs with the error envelope, When
// Run fails, Then the error is an *APIError carrying the 500 status, the
// RUN_START code, and the server's message.
func TestRemoteErrorEnvelope(t *testing.T) {
	f := &fakeServe{failPOSTRuns: true}
	c := newTestClient(t, f)
	_, err := c.Run(t.Context(), RunRequest{Source: "/repo"})
	if err == nil {
		t.Fatal("failing runs accepted")
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != 500 || apiErr.Code != "RUN_START" || apiErr.Message != "boom" {
		t.Fatalf("error = %+v", err)
	}
}

// Given a fake serve with a terminal job and three SSE events, When the
// stream is consumed from 0 and from since=2, then with a non-terminal job
// and a failing callback, Then all three events replay in order, since=2
// replays only the tail, a non-terminal job surfaces the service's error
// frame, and the callback's error stops the stream.
func TestRemoteEventsStream(t *testing.T) {
	f := &fakeServe{}
	f.setJob(Status{JobID: "j_abc123", State: StateDone, Stage: "finalizing"})
	f.mu.Lock()
	f.events = []Event{
		{ID: "j_abc123", Seq: 1, Type: EventStageStarted, Stage: "checking"},
		{ID: "j_abc123", Seq: 2, Type: EventStageFinished, Stage: "checking"},
		{ID: "j_abc123", Seq: 3, Type: EventJobResult, Stage: "done",
			Error: &EventError{Code: "OK", Message: "finished"}},
	}
	f.mu.Unlock()
	c := newTestClient(t, f)

	var seen []Event
	err := c.Events(t.Context(), "j_abc123", 0, func(ev Event) error {
		seen = append(seen, ev)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[0].Seq != 1 || seen[2].Type != EventJobResult || seen[2].Error.Code != "OK" {
		t.Fatalf("events = %+v", seen)
	}

	// since=2 replays only the tail.
	seen = nil
	if err := c.Events(t.Context(), "j_abc123", 2, func(ev Event) error {
		seen = append(seen, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Seq != 3 {
		t.Fatalf("since=2 events = %+v", seen)
	}

	// A non-terminal job surfaces the service's error frame.
	f.setJob(Status{JobID: "j_abc123", State: StateGenerating})
	if err := c.Events(t.Context(), "j_abc123", 99, func(Event) error { return nil }); err == nil {
		t.Fatal("error frame swallowed")
	}

	// The callback's error stops the stream.
	if err := c.Events(t.Context(), "j_abc123", 0, func(Event) error { return context.Canceled }); err == nil {
		t.Fatal("callback error swallowed")
	}
}

// Given a job that flips from generating to done while Wait polls, When
// Wait returns, Then it reports the terminal done state without error.
func TestRemoteWaitPollsToTerminal(t *testing.T) {
	f := &fakeServe{}
	f.setJob(Status{JobID: "j_abc123", State: StateGenerating})
	c := newTestClient(t, f)
	c.poll = time.Millisecond

	go func() {
		time.Sleep(5 * time.Millisecond)
		f.setJob(Status{JobID: "j_abc123", State: StateDone})
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, err := c.Wait(ctx, "j_abc123")
	if err != nil || st.State != StateDone {
		t.Fatalf("wait = %+v %v", st, err)
	}
	if !IsTerminal(st.State) {
		t.Fatalf("wait returned non-terminal state %q", st.State)
	}
}
