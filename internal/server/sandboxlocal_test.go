package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/runexec"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/partners/sandbox/applecontainer"
	"github.com/rs/zerolog"
)

// fakeLocalSandbox stands in for a provisioned sandbox: only Close is
// exercised; the nil interface embed makes any other method a panic,
// which is the honest failure for a test that did not expect it.
type fakeLocalSandbox struct {
	executor.Executor
	cfg    applecontainer.Config
	closed bool
}

func (f *fakeLocalSandbox) Close() error {
	f.closed = true
	return nil
}

func newSandboxTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.Static == nil {
		cfg.Static = fstest.MapFS{}
	}
	if cfg.Logger.GetLevel() == zerolog.NoLevel {
		cfg.Logger = zerolog.Nop()
	}
	return New(cfg)
}

// Given a settings store with the local sandbox off, then enabled without a
// probe, then enabled with an unsupported probe,
// When decorateRunSandbox decorates each run ctx,
// Then the off setting injects nothing (no executor, no teardown), the
// missing probe fails closed with an actionable "does not support" error
// and no teardown, and the unsupported probe fails closed carrying its
// reason.
func TestDecorateRunSandboxDisabledAndGated(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Off setting: no decoration, no teardown.
	s := newSandboxTestServer(t, Config{Settings: st})
	ctx, td, err := s.decorateRunSandbox(context.Background(), "/tmp/w")
	if err != nil || td != nil {
		t.Fatalf("off setting: td=%v err=%v", td != nil, err)
	}
	if _, ok := runexec.RunExecutorFrom(ctx); ok {
		t.Fatal("off setting must not inject a run executor")
	}

	// Enabled without a probe: fail closed with an actionable error.
	cfg := st.Load()
	cfg.LocalSandboxEnabled = true
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	_, td, err = s.decorateRunSandbox(context.Background(), "/tmp/w")
	if err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("expected fail-closed error, got %v", err)
	}
	if td != nil {
		t.Fatal("failed provisioning must not return a teardown")
	}

	// Enabled but unsupported probe: fail closed carrying the reason.
	s2 := newSandboxTestServer(t, Config{Settings: st, LocalSandboxProbe: func() applecontainer.Status {
		return applecontainer.Status{Supported: false, Reason: "needs Apple Silicon"}
	}})
	_, _, err = s2.decorateRunSandbox(context.Background(), "/tmp/w")
	if err == nil || !strings.Contains(err.Error(), "needs Apple Silicon") {
		t.Fatalf("expected reason-carrying error, got %v", err)
	}
}

// Given a supported probe and a fake provisioner with the enabled store
// carrying an image,
// When decorateRunSandbox decorates a run,
// Then the sandbox is built with the configured image and the run's host
// root, the run executor is injected into the ctx, the sandbox lives until
// teardown, and teardown closes it.
func TestDecorateRunSandboxProvisions(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := st.Load()
	cfg.LocalSandboxEnabled = true
	cfg.LocalSandboxImage = "docker.io/library/alpine:3.21"
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	fake := &fakeLocalSandbox{}
	var built *applecontainer.Config
	s := newSandboxTestServer(t, Config{
		Settings: st,
		LocalSandboxProbe: func() applecontainer.Status {
			return applecontainer.Status{Supported: true, CLIVersion: "1.8.0"}
		},
		LocalSandboxNew: func(c applecontainer.Config) (executor.Executor, error) {
			built = &c
			return fake, nil
		},
	})
	ctx, td, err := s.decorateRunSandbox(context.Background(), "/tmp/woca-ws")
	if err != nil {
		t.Fatal(err)
	}
	if td == nil {
		t.Fatal("expected teardown")
	}
	if built == nil || built.Image != "docker.io/library/alpine:3.21" || built.HostRoot != "/tmp/woca-ws" {
		t.Fatalf("config = %+v", built)
	}
	x, ok := runexec.RunExecutorFrom(ctx)
	if !ok || x != executor.Executor(fake) {
		t.Fatal("expected the run executor injected into ctx")
	}
	if fake.closed {
		t.Fatal("sandbox must live until teardown")
	}
	td()
	if !fake.closed {
		t.Fatal("teardown must close the sandbox")
	}
}

// Given the dispatch posture (workers own sandboxing elsewhere — the local
// VM must never stack on top of it) with the local sandbox enabled and
// supported,
// When decorateRunSandbox decorates a run,
// Then nothing is provisioned and no teardown is returned.
func TestDecorateRunSandboxSkipsOffHostPostures(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := st.Load()
	cfg.LocalSandboxEnabled = true
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	s := newSandboxTestServer(t, Config{
		Settings:          st,
		LocalSandboxProbe: func() applecontainer.Status { return applecontainer.Status{Supported: true} },
		LocalSandboxNew: func(c applecontainer.Config) (executor.Executor, error) {
			t.Fatal("dispatch posture must not provision a local sandbox")
			return nil, nil
		},
	})
	// dispatch is normally derived in New from DispatchToQueue+RunLedger;
	// poke it directly for the unit (the field is unexported).
	s.dispatch = true
	_, td, err := s.decorateRunSandbox(context.Background(), "/tmp/w")
	if err != nil || td != nil {
		t.Fatalf("dispatch posture: td=%v err=%v", td != nil, err)
	}
}

// Given a supported sandbox probe behind the settings API,
// When settings are GET and the local-sandbox keys are PUT,
// Then GET carries the keys with the capability block (supported, CLI
// version, no reason), the PUT flips the switch and stores the image with
// ok and no restart requirement (changes apply on the next run).
func TestSettingsAPILocalSandbox(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := newSandboxTestServer(t, Config{
		Settings: st,
		LocalSandboxProbe: func() applecontainer.Status {
			return applecontainer.Status{Supported: true, CLIVersion: "1.8.0", CLIPath: "/opt/x/container"}
		},
	})

	// GET carries the keys and the capability block.
	rec := httptest.NewRecorder()
	s.handleGetSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	var got struct {
		LocalSandboxEnabled   bool   `json:"local_sandbox_enabled"`
		LocalSandboxImage     string `json:"local_sandbox_image"`
		LocalSandboxSupported bool   `json:"local_sandbox_supported"`
		LocalSandboxVersion   string `json:"local_sandbox_version"`
		LocalSandboxReason    string `json:"local_sandbox_reason"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.LocalSandboxEnabled || !got.LocalSandboxSupported || got.LocalSandboxVersion != "1.8.0" || got.LocalSandboxReason != "" {
		t.Fatalf("capability block = %+v", got)
	}

	// PUT flips the switch and stores the image; the response reports
	// success without a restart requirement.
	rec2 := httptest.NewRecorder()
	s.handleUpdateSettings(rec2, httptest.NewRequest(http.MethodPut, "/api/settings",
		strings.NewReader(`{"local_sandbox_enabled":true,"local_sandbox_image":"docker.io/library/alpine:3.21"}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", rec2.Code, rec2.Body.String())
	}
	var out struct {
		OK              bool `json:"ok"`
		RestartRequired bool `json:"restart_required"`
	}
	if err := json.NewDecoder(rec2.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatal("PUT failed")
	}
	if out.RestartRequired {
		t.Fatal("local sandbox changes apply on the next run, no restart")
	}
	snap := st.Load()
	if !snap.LocalSandboxEnabled || snap.LocalSandboxImage != "docker.io/library/alpine:3.21" {
		t.Fatalf("stored = %+v", snap)
	}
}

// Given an unsupported sandbox probe,
// When settings are GET,
// Then the API surfaces the unsupported posture's reason so the UI can
// explain the disabled switch.
func TestSettingsAPILocalSandboxUnsupportedReason(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := newSandboxTestServer(t, Config{
		Settings: st,
		LocalSandboxProbe: func() applecontainer.Status {
			return applecontainer.Status{Supported: false, Reason: "the local sandbox requires Apple Silicon"}
		},
	})
	rec := httptest.NewRecorder()
	s.handleGetSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	var got struct {
		LocalSandboxSupported bool   `json:"local_sandbox_supported"`
		LocalSandboxReason    string `json:"local_sandbox_reason"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.LocalSandboxSupported || got.LocalSandboxReason != "the local sandbox requires Apple Silicon" {
		t.Fatalf("reason block = %+v", got)
	}
}
