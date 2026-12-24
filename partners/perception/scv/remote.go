// remote.go is the HTTP client for the SCV service (REST + SSE under
// api/v1): job lifecycle types, run control (Run/Resume/Cancel/Wait),
// SSE event streaming, and the model-config and health endpoints.

package scv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Job lifecycle states, the exact wire strings of the SCV service.
const (
	StatePending    = "pending"
	StateChecking   = "checking"
	StatePreparing  = "preparing"
	StateDetecting  = "detecting"
	StateAnalyzing  = "analyzing"
	StateGrading    = "grading"
	StateQueryTier  = "query_tier"
	StateGenerating = "generating"
	StateFinalizing = "finalizing"
	StateDone       = "done"
	StateFailed     = "failed"
	StateCancelled  = "cancelled"
	StateSkipped    = "skipped"
)

// IsTerminal reports whether a job state is one a job never leaves:
// done, failed, cancelled, or skipped.
func IsTerminal(state string) bool {
	switch state {
	case StateDone, StateFailed, StateCancelled, StateSkipped:
		return true
	default:
		return false
	}
}

// Event types on the job event log (the SSE frames carry the same
// objects).
const (
	EventStageStarted     = "stage_started"
	EventStageFinished    = "stage_finished"
	EventStageFailed      = "stage_failed"
	EventDegraded         = "degraded"
	EventArtifactProduced = "artifact_produced"
	EventJobResult        = "job_result"
)

// Client talks to an SCV HTTP service (`scv serve`, REST + SSE under
// /api/v1). It is safe for concurrent use. The service has no
// authentication of its own — bind it to a private interface.
type Client struct {
	base    *url.URL
	http    *http.Client
	timeout time.Duration
	poll    time.Duration
}

func newClient(cfg RemoteConfig) (*Client, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("scv: endpoint is required")
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("scv: invalid endpoint %q", cfg.Endpoint)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = time.Second
	}
	return &Client{base: u, http: &http.Client{}, timeout: timeout, poll: poll}, nil
}

// RunRequest is one SCV analysis run. The JSON keys are frozen by the
// service (it decodes its own tag-less struct, so the keys are the Go
// field names).
type RunRequest struct {
	// Source is a git URL, a local git worktree, or a local directory.
	Source string `json:"Source"`
	// Project names the analysis directory (<root>/<project>); empty
	// derives from the source.
	Project string `json:"Project"`
	// OutputDir relocates the analysis artifacts (structure.vg included).
	OutputDir string `json:"OutputDir"`
	// Lang is the document language (en | zh-cn); empty uses the
	// service's configured default.
	Lang string `json:"Lang"`
	// SkipUnchanged skips a run whose HEAD commit matches the last one.
	SkipUnchanged bool `json:"SkipUnchanged"`
	// AllowDegraded finishes with warnings where a strict run would fail.
	AllowDegraded bool `json:"AllowDegraded"`
	// Force reanalyzes even when the commit is unchanged.
	Force bool `json:"Force"`
}

// RunStart is the accepted answer of a run or resume submission.
type RunStart struct {
	JobID       string `json:"job_id"`
	ResumedFrom string `json:"resumed_from"`
}

// Status is the durable snapshot of one job.
type Status struct {
	JobID       string         `json:"job_id"`
	State       string         `json:"state"`
	Stage       string         `json:"stage"`
	StartedAt   time.Time      `json:"started_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	Detail      map[string]any `json:"detail,omitempty"`
	ResumedFrom string         `json:"resumed_from,omitempty"`
	Live        bool           `json:"live"`
}

// EventError is the error payload of stage_failed and job_result events.
type EventError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	LogTail   string `json:"log_tail"`
}

// Event is one line of a job's event log.
type Event struct {
	ID     string         `json:"id"`
	Seq    int            `json:"seq"`
	TS     time.Time      `json:"ts"`
	Type   string         `json:"type"`
	Stage  string         `json:"stage"`
	Detail map[string]any `json:"detail,omitempty"`
	Error  *EventError    `json:"error,omitempty"`
}

// DocProgress is the state of one generated document.
type DocProgress struct {
	Slug    string `json:"slug"`
	File    string `json:"file"`
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
	Resumed bool   `json:"resumed"`
}

// Progress aggregates the event stream into a stage-level view.
type Progress struct {
	JobID       string        `json:"job_id"`
	State       string        `json:"state"`
	Stage       string        `json:"stage"`
	StageIndex  int           `json:"stage_index"`
	StageCount  int           `json:"stage_count"`
	Percent     int           `json:"percent"`
	Estimated   bool          `json:"estimated"`
	Documents   []DocProgress `json:"documents"`
	DoneDocs    int           `json:"done_docs"`
	TotalDocs   int           `json:"total_docs"`
	Degraded    []string      `json:"degraded,omitempty"`
	ResumedFrom string        `json:"resumed_from,omitempty"`
	UpdatedAt   time.Time     `json:"updated_at"`
	Error       *EventError   `json:"error,omitempty"`
}

// ModelConfig is the service's model configuration. GET redacts the API
// key; PUT accepts a literal key, which the service stores mode 0600 in
// its own home — the value never persists in config.json.
type ModelConfig struct {
	Provider    string  `json:"provider"`
	BaseURL     string  `json:"base_url,omitempty"`
	Model       string  `json:"model"`
	APIKey      string  `json:"api_key,omitempty"`
	Lang        string  `json:"lang,omitempty"`
	TimeoutS    int     `json:"timeout_s,omitempty"`
	Retry       int     `json:"retry,omitempty"`
	MaxTokens   int     `json:"max_tokens,omitempty"`
	Temperature float64 `json:"temperature,omitempty"`
}

// APIError is a non-2xx answer from the service.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("scv: api %d %s: %s", e.StatusCode, e.Code, e.Message)
}

// Health is the liveness answer.
type Health struct {
	Status string `json:"status"`
	Home   string `json:"home"`
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("scv: encode request: %w", err)
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiErrorFrom(resp)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("scv: decode %s: %w", path, err)
		}
	}
	return nil
}

func apiErrorFrom(resp *http.Response) error {
	apiErr := &APIError{StatusCode: resp.StatusCode}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err == nil && env.Error.Code != "" {
		apiErr.Code, apiErr.Message = env.Error.Code, env.Error.Message
		return apiErr
	}
	apiErr.Code = fmt.Sprintf("HTTP_%d", resp.StatusCode)
	apiErr.Message = resp.Status
	return apiErr
}

// Health checks liveness.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "api/v1/healthz", nil, &h)
	return h, err
}

// Env returns the service's dependency snapshot (decoded as-is; the
// shape is the scv CLI's own env report).
func (c *Client) Env(ctx context.Context) (map[string]any, error) {
	var env map[string]any
	err := c.do(ctx, http.MethodGet, "api/v1/env", nil, &env)
	return env, err
}

// Model returns the effective model configuration, API key redacted.
func (c *Client) Model(ctx context.Context) (*ModelConfig, error) {
	var m ModelConfig
	if err := c.do(ctx, http.MethodGet, "api/v1/model", nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// SetModel merges cfg into the stored configuration and persists it.
// Only non-zero fields are applied (the service's merge semantics).
func (c *Client) SetModel(ctx context.Context, cfg ModelConfig) (*ModelConfig, error) {
	var m ModelConfig
	if err := c.do(ctx, http.MethodPut, "api/v1/model", cfg, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// TestModel sends one probe through the configured model.
func (c *Client) TestModel(ctx context.Context) (string, error) {
	var out struct {
		Status string `json:"status"`
		Reply  string `json:"reply"`
	}
	if err := c.do(ctx, http.MethodPost, "api/v1/model/test", struct{}{}, &out); err != nil {
		return "", err
	}
	return out.Reply, nil
}

// Run starts an analysis run and returns as soon as the job id is
// stable. Follow it with Job, Progress, Events, or Wait.
func (c *Client) Run(ctx context.Context, req RunRequest) (RunStart, error) {
	var start RunStart
	err := c.do(ctx, http.MethodPost, "api/v1/runs", req, &start)
	return start, err
}

// ListJobs lists every job the service knows, newest state included.
func (c *Client) ListJobs(ctx context.Context) ([]Status, error) {
	var out struct {
		Jobs []Status `json:"jobs"`
	}
	if err := c.do(ctx, http.MethodGet, "api/v1/jobs", nil, &out); err != nil {
		return nil, err
	}
	return out.Jobs, nil
}

// Job reads one job's current snapshot.
func (c *Client) Job(ctx context.Context, id string) (*Status, error) {
	var st Status
	if err := c.do(ctx, http.MethodGet, "api/v1/jobs/"+url.PathEscape(id), nil, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// Progress reads one job's stage-level progress.
func (c *Client) Progress(ctx context.Context, id string) (*Progress, error) {
	var p Progress
	if err := c.do(ctx, http.MethodGet, "api/v1/jobs/"+url.PathEscape(id)+"/progress", nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Cancel cancels one job, returning the state it landed in.
func (c *Client) Cancel(ctx context.Context, id string) (string, error) {
	var out struct {
		State     string `json:"state"`
		Cancelled bool   `json:"cancelled"`
	}
	if err := c.do(ctx, http.MethodPost, "api/v1/jobs/"+url.PathEscape(id)+"/cancel", struct{}{}, &out); err != nil {
		return "", err
	}
	return out.State, nil
}

// Resume continues an interrupted, failed, or cancelled job.
func (c *Client) Resume(ctx context.Context, id string) (RunStart, error) {
	var start RunStart
	err := c.do(ctx, http.MethodPost, "api/v1/jobs/"+url.PathEscape(id)+"/resume", struct{}{}, &start)
	return start, err
}

// Events streams one job's event log over SSE, calling fn for every
// event after seq since (0 replays the whole log). The stream ends when
// the job reaches a terminal state or ctx is done; an error frame from
// the service surfaces as an error. Events arrive in seq order.
func (c *Client) Events(ctx context.Context, id string, since int, fn func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base.String()+"api/v1/jobs/"+url.PathEscape(id)+"/events?since="+strconv.Itoa(since), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiErrorFrom(resp)
	}
	// SSE: `data: {json}` frames, `event: error` frames carrying a
	// quoted message. log_tail payloads reach 2000 chars; 1 MiB covers
	// any frame the service emits.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var eventName string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data := strings.TrimPrefix(line, "data:")
			if eventName == "error" {
				var msg string
				if err := json.Unmarshal([]byte(data), &msg); err == nil {
					msg = data
				}
				return fmt.Errorf("scv: event stream: %s", msg)
			}
			var ev Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return fmt.Errorf("scv: decode event: %w", err)
			}
			eventName = ""
			if err := fn(ev); err != nil {
				return err
			}
		case line == "":
			eventName = ""
		}
	}
	return sc.Err()
}

// Wait polls one job until it reaches a terminal state and returns the
// final snapshot (ctx bounds the wait). A job already terminal returns
// immediately.
func (c *Client) Wait(ctx context.Context, id string) (*Status, error) {
	t := time.NewTicker(c.poll)
	defer t.Stop()
	for {
		st, err := c.Job(ctx, id)
		if err != nil {
			return nil, err
		}
		if IsTerminal(st.State) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-t.C:
		}
	}
}
