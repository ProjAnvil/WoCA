package server

// Queue-dispatch tests (Phase 3 wiring): with DispatchToQueue, run creation
// enqueues a worker-executable run instead of executing in-process, SSE
// streams the ledger regardless, and the cross-instance session constraint
// surfaces as 409. RunsOffHost opens /api/runs to non-local tenants while
// every other host surface stays gated.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/projanvil/woca/internal/platform/tenancy"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

func newDispatchServer(t *testing.T, runsOffHost bool) (*Server, *runstate.Ledger, *httptest.Server) {
	t.Helper()
	ledger := openRunLedger(t)
	s := New(Config{
		Agent: newScriptedAgent(t, "never-executed-here"), Static: fstest.MapFS{},
		Logger: zerolog.Nop(), SessionDir: t.TempDir(), WorkDir: t.TempDir(),
		RunLedger: ledger, DispatchToQueue: true, RunsOffHost: runsOffHost,
	})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return s, ledger, srv
}

func dispatchPost(t *testing.T, url, sessionID, prompt string) *http.Response {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"session_id": sessionID, "prompt": prompt})
	resp, err := http.Post(url+"/api/runs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// A dispatched run is born queued with its execution environment in the
// config snapshot, and the local process never registers it.
func TestDispatchEnqueuesWorkerRun(t *testing.T) {
	s, ledger, srv := newDispatchServer(t, false)
	ws := t.TempDir()
	body, _ := json.Marshal(map[string]any{"session_id": "s-dispatch", "prompt": "queue me", "workspace": ws})
	resp, err := http.Post(srv.URL+"/api/runs", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if out.RunID == "" {
		t.Fatal("no run id")
	}
	row, ok, err := ledger.Row(t.Context(), out.RunID)
	if err != nil || !ok {
		t.Fatalf("ledger row ok=%v err=%v", ok, err)
	}
	if row.Status != runstate.StatusQueued {
		t.Fatalf("status = %q want queued", row.Status)
	}
	if row.Owner != "" {
		t.Fatalf("queued row already owned by %q", row.Owner)
	}
	snap, err := runstate.ParseSnapshot(row.ConfigSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Prompt != "queue me" || snap.SessionID != "s-dispatch" || snap.Workspace != ws || snap.ThreadID == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if r := s.lookupRun(out.RunID); r != nil {
		t.Fatal("dispatched run must not be registered locally (SSE must fall through to the ledger)")
	}
}

// The session's busy row marks the dispatched run, and the ledger SSE tail
// streams a worker-executed run to completion.
func TestDispatchSSEStreamsLedgerEvents(t *testing.T) {
	_, ledger, srv := newDispatchServer(t, false)
	resp := dispatchPost(t, srv.URL, "s-sse", "stream me")
	var out struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()

	// Simulate the worker: claim, mirror events, finish.
	ctx := t.Context()
	run, err := ledger.Claim(ctx, "worker-test", time.Minute)
	if err != nil || run == nil {
		t.Fatalf("claim = %v, %v", run, err)
	}
	if run.RunID != out.RunID {
		t.Fatalf("claimed %q, dispatched %q", run.RunID, out.RunID)
	}
	for _, ev := range []struct {
		kind, payload string
	}{
		{"run_started", `{}`},
		{"delta", `{"text":"worker reply"}`},
	} {
		if _, err := ledger.Append(ctx, out.RunID, runstate.Event{Kind: ev.kind, Payload: ev.payload}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ledger.Finish(ctx, out.RunID, "worker-test", "done"); err != nil {
		t.Fatal(err)
	}
	_, _ = ledger.Append(ctx, out.RunID, runstate.Event{Kind: "done", Payload: `{"cancelled":false}`})

	frames := followSSE(t, srv.URL+"/api/runs/"+out.RunID+"/events", "")
	if len(frames) == 0 {
		t.Fatal("no SSE frames")
	}
	last := frames[len(frames)-1]
	if last.event != "done" {
		t.Fatalf("terminal frame = %q", last.event)
	}
}

// A second dispatch for a session with an active run is rejected with 409
// (the ledger's one_active_run_per_session constraint is the gate).
func TestDispatchRejectsActiveSession(t *testing.T) {
	_, _, srv := newDispatchServer(t, false)
	resp := dispatchPost(t, srv.URL, "s-busy", "first")
	resp.Body.Close()
	second := dispatchPost(t, srv.URL, "s-busy", "second")
	defer second.Body.Close()
	if second.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d want 409", second.StatusCode)
	}
}

// tenantProvider authenticates every credential as one fixed tenant.
type tenantProvider struct{ tenant string }

func (p tenantProvider) Authenticate(context.Context, string) (tenancy.Context, error) {
	return tenancy.Context{TenantID: p.tenant}, nil
}

// RunsOffHost admits a non-local tenant to /api/runs but keeps every other
// host surface forbidden; without it the run surface stays local-gated.
// With it, the dynamic sandbox gate applies (design §10.2 M-3): an
// off-host deployment without an enabled sandbox backend fails closed,
// and a sandboxed one needs a live sandbox-capable executor to dispatch.
func TestRunsOffHostGate(t *testing.T) {
	for _, tc := range []struct {
		offHost              bool
		sandbox              func() bool
		liveSandboxExecutor  bool
		runStatus, setStatus int
	}{
		{false, nil, false, http.StatusForbidden, http.StatusForbidden},                                 // no sandbox backend: fail closed
		{true, nil, false, http.StatusForbidden, http.StatusForbidden},                                  // no sandbox backend: fail closed
		{true, func() bool { return true }, false, http.StatusServiceUnavailable, http.StatusForbidden}, // no capable executor
		{true, func() bool { return true }, true, http.StatusOK, http.StatusForbidden},
	} {
		db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "runs.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		ledger, err := runstate.New(db)
		if err != nil {
			t.Fatal(err)
		}
		if tc.liveSandboxExecutor {
			if err := db.SetConfigAck(wocadb.ConfigAck{
				ServiceID: "exec-gate", Role: "executor", Generation: "g1",
				Capabilities: "sandbox", UpdatedAt: wocadb.Now(),
			}); err != nil {
				t.Fatal(err)
			}
		}
		s := New(Config{
			Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
			SessionDir: t.TempDir(), WorkDir: t.TempDir(),
			RunLedger: ledger, DispatchToQueue: true, RunsOffHost: tc.offHost,
			RunStateDB:     db,
			SandboxEnabled: tc.sandbox,
			Auth:           tenantProvider{tenant: "tenant-a"},
		})
		srv := httptest.NewServer(s.Handler())
		run := dispatchPost(t, srv.URL, "s-remote", "from afar")
		run.Body.Close()
		if run.StatusCode != tc.runStatus {
			t.Fatalf("offHost=%v: /api/runs status = %d want %d", tc.offHost, run.StatusCode, tc.runStatus)
		}
		settingsResp, err := http.Get(srv.URL + "/api/settings")
		if err != nil {
			t.Fatal(err)
		}
		settingsResp.Body.Close()
		if settingsResp.StatusCode != tc.setStatus {
			t.Fatalf("offHost=%v: /api/settings status = %d want %d", tc.offHost, settingsResp.StatusCode, tc.setStatus)
		}
		srv.Close()
	}
}

// Message-plane settings round-trip through the settings API and apply live
// (no restart flag): the plane resolver reads the store per operation.
func TestMsgPlaneSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := settingsstore.Open("sqlite:" + filepath.Join(dir, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: dir, WorkDir: dir, Settings: st,
		RunLedger: openRunLedger(t), DispatchToQueue: true,
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	// Set pg+nats with a URL.
	body, _ := json.Marshal(map[string]any{
		"msg_plane_mode": "pg+nats", "msg_plane_nats_url": "nats://plane:4222",
	})
	resp, err := http.NewRequest(http.MethodPut, srv.URL+"/api/settings", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	put, err := http.DefaultClient.Do(resp)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK              bool `json:"ok"`
		RestartRequired bool `json:"restart_required"`
	}
	_ = json.NewDecoder(put.Body).Decode(&out)
	put.Body.Close()
	if !out.OK || out.RestartRequired {
		t.Fatalf("update = ok:%v restart:%v (message plane must apply live)", out.OK, out.RestartRequired)
	}

	get, err := http.Get(srv.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer get.Body.Close()
	var cfg struct {
		Mode    string `json:"msg_plane_mode"`
		NATSURL string `json:"msg_plane_nats_url"`
	}
	_ = json.NewDecoder(get.Body).Decode(&cfg)
	if cfg.Mode != "pg+nats" || cfg.NATSURL != "nats://plane:4222" {
		t.Fatalf("msg plane settings = %+v", cfg)
	}
	// The store the resolver reads already carries the new plane.
	if c := st.Load(); c.MsgPlaneMode != "pg+nats" || c.MsgPlaneNATSURL != "nats://plane:4222" {
		t.Fatalf("store = %+v", c)
	}

	// A personal edition (no queue dispatch) rejects the enterprise
	// message-plane keys instead of storing no-op configuration.
	personal := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: dir, WorkDir: dir, Settings: st,
	})
	psrv := httptest.NewServer(personal.Handler())
	defer psrv.Close()
	pget, err := http.Get(psrv.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	var pcfg struct {
		Available bool `json:"msg_plane_available"`
	}
	_ = json.NewDecoder(pget.Body).Decode(&pcfg)
	pget.Body.Close()
	if pcfg.Available {
		t.Fatal("personal edition must not report the message plane available")
	}
	pbody, _ := json.Marshal(map[string]any{"msg_plane_mode": "pg+nats"})
	preq, _ := http.NewRequest(http.MethodPut, psrv.URL+"/api/settings", bytes.NewReader(pbody))
	presp, err := http.DefaultClient.Do(preq)
	if err != nil {
		t.Fatal(err)
	}
	presp.Body.Close()
	if presp.StatusCode != http.StatusBadRequest {
		t.Fatalf("personal edition msg-plane write status = %d want 400", presp.StatusCode)
	}

	// Invalid mode values are rejected.
	bad, _ := json.Marshal(map[string]any{"msg_plane_mode": "nats-only"})
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/settings", bytes.NewReader(bad))
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid mode status = %d want 400", r2.StatusCode)
	}
}

// TestLangfusePluginSettingsRoundTrip: the Langfuse plugin is a
// personal-form surface — writes persist there, and GET reports the
// console-managed flag false.
func TestLangfusePluginSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := settingsstore.Open("sqlite:" + filepath.Join(dir, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: dir, WorkDir: dir, Settings: st,
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	body, _ := json.Marshal(map[string]any{
		"langfuse_enabled": true, "langfuse_base_url": "https://lf.example",
		"langfuse_public_key": "pk-lf", "langfuse_secret_key": "sk-lf",
	})
	put, err := http.NewRequest(http.MethodPut, srv.URL+"/api/settings", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	putResp, err := http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK              bool   `json:"ok"`
		RestartRequired bool   `json:"restart_required"`
		Error           string `json:"error"`
	}
	_ = json.NewDecoder(putResp.Body).Decode(&out)
	putResp.Body.Close()
	if !out.OK || !out.RestartRequired {
		t.Fatalf("update = ok:%v restart:%v status:%d err:%q (sink installs at agent assembly)", out.OK, out.RestartRequired, putResp.StatusCode, out.Error)
	}

	get, err := http.Get(srv.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer get.Body.Close()
	var cfg struct {
		LangfuseEnabled        bool   `json:"langfuse_enabled"`
		LangfuseBaseURL        string `json:"langfuse_base_url"`
		LangfusePublicKey      string `json:"langfuse_public_key"`
		LangfuseSecretKeySet   bool   `json:"langfuse_secret_key_set"`
		LangfuseConsoleManaged bool   `json:"langfuse_console_managed"`
	}
	_ = json.NewDecoder(get.Body).Decode(&cfg)
	if !cfg.LangfuseEnabled || cfg.LangfuseBaseURL != "https://lf.example" || cfg.LangfusePublicKey != "pk-lf" {
		t.Fatalf("langfuse fields = %+v", cfg)
	}
	if !cfg.LangfuseSecretKeySet {
		t.Fatal("secret key not reported as set")
	}
	if cfg.LangfuseConsoleManaged {
		t.Fatal("personal deployment must not report console management")
	}
	if got := st.GetSecret(settings.SecretLangfuseSecretKey); got != "sk-lf" {
		t.Fatalf("secret stored = %q", got)
	}
}

// TestLangfusePluginEnterpriseWriteRejected: enterprise deployments own
// observability from the console — serve-side user writes are rejected
// regardless of role.
func TestLangfusePluginEnterpriseWriteRejected(t *testing.T) {
	dir := t.TempDir()
	st, err := settingsstore.Open("sqlite:" + filepath.Join(dir, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: dir, WorkDir: dir, Settings: st,
		ObservabilityConsoleManaged: true,
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	body, _ := json.Marshal(map[string]any{"langfuse_enabled": true})
	put, err := http.NewRequest(http.MethodPut, srv.URL+"/api/settings", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	putResp, err := http.DefaultClient.Do(put)
	if err != nil {
		t.Fatal(err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("enterprise langfuse write status = %d, want 400", putResp.StatusCode)
	}

	get, err := http.Get(srv.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer get.Body.Close()
	var cfg struct {
		LangfuseConsoleManaged bool `json:"langfuse_console_managed"`
	}
	_ = json.NewDecoder(get.Body).Decode(&cfg)
	if !cfg.LangfuseConsoleManaged {
		t.Fatal("enterprise deployment must report console management")
	}
}
