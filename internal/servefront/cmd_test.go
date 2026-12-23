package servefront

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/internal/assembly"
	"github.com/spf13/cobra"
)

// Given an isolated env, seeded settings and a fake OpenAI backend, When
// Serve runs until its short-lived context expires, Then it returns
// without error (the full personal-edition serve path succeeds).
func TestServeFunc(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	if err := Serve(ctx, opts, "127.0.0.1:0", true, ""); err != nil {
		t.Fatalf("Serve = %v", err)
	}
}

// Given an options struct with a bogus log level, When Serve runs, Then
// it fails with the log-level error.
func TestServeBadLogLevel(t *testing.T) {
	opts := assembly.Options{Options: agentbuild.Options{LogLevel: "bogus"}}
	if err := Serve(t.Context(), opts, "127.0.0.1:0", true, ""); err == nil {
		t.Fatal("expected log-level error")
	}
}

// Given registered flags and a serve command wired to Serve with
// --no-browser and full provider args, When the command executes under a
// short-lived context, Then the RunE wiring succeeds end to end.
func TestServeCmdNoBrowser(t *testing.T) {
	// Cover the serveCmd RunE wiring (flag → Serve) with an immediate cancel.
	home := isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")

	root := &cobra.Command{Use: "woca"}
	opts := &assembly.Options{}
	assembly.RegisterFlags(root.PersistentFlags(), opts)
	root.AddCommand(NewServeCmdWithEdition(opts, Edition{}))
	root.SetArgs([]string{"serve", "--addr", "127.0.0.1:0", "--no-browser",
		"--provider", "openai", "--model", "m", "--api-key", "k", "--base-url", url,
		"--workdir", t.TempDir(), "--db", filepath.Join(home, "woca.db")})
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	root.SetContext(ctx)
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("serve cmd = %v", err)
	}
}

// fakeObs records the Observability seam calls.
type fakeObs struct {
	installed  int
	wrapped    int
	shutdowned int
}

func (*fakeObs) SetRunState(int64, int64) {}

func (f *fakeObs) Install(context.Context) error { f.installed++; return nil }
func (f *fakeObs) Wrap(h http.Handler) http.Handler {
	f.wrapped++
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "obs-healthz")
			return
		}
		h.ServeHTTP(w, r)
	})
}
func (f *fakeObs) Shutdown(context.Context) error { f.shutdowned++; return nil }

// Given an edition whose observability seam is a recording fake, When
// ServeWithEdition runs a full serve cycle, Then Install runs once, Wrap
// covers both the startup placeholder and the final handler, and Shutdown
// runs exactly once.
func TestServeWithObservabilitySeam(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	obs := &fakeObs{}
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	if err := ServeWithEdition(ctx, opts, "127.0.0.1:0", true, "", Edition{obs: obs}); err != nil {
		t.Fatalf("ServeWithEdition = %v", err)
	}
	if obs.installed != 1 {
		t.Errorf("installed = %d, want 1", obs.installed)
	}
	if obs.wrapped < 2 {
		t.Errorf("wrapped = %d, want >=2 (startup placeholder + final handler)", obs.wrapped)
	}
	if obs.shutdowned != 1 {
		t.Errorf("shutdowned = %d, want 1", obs.shutdowned)
	}
}

// Given an observability seam whose Install fails, When ServeWithEdition
// runs, Then Serve aborts with the install error and Shutdown never runs.
func TestServeWithObsInstallError(t *testing.T) {
	isolateEnv(t)
	seedSettings(t, [2]string{"memory-engine", "none"})
	url := fakeOpenAI(t, "hi")
	opts := baseOpts(t, url)
	failing := &failingObs{}
	if err := ServeWithEdition(t.Context(), opts, "127.0.0.1:0", true, "", Edition{obs: failing}); err == nil {
		t.Fatal("expected install error to abort Serve")
	}
	if failing.obs.shutdowned != 0 {
		t.Errorf("shutdown must not run after a failed install")
	}
}

type failingObs struct{ obs fakeObs }

func (f *failingObs) Install(context.Context) error      { return errors.New("no provider") }
func (f *failingObs) Wrap(h http.Handler) http.Handler   { return h }
func (f *failingObs) Shutdown(ctx context.Context) error { return f.obs.Shutdown(ctx) }
func (f *failingObs) SetRunState(active, queued int64)   { f.obs.SetRunState(active, queued) }
