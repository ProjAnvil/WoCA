package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"testing/fstest"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/scvidx"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// newScvTestServer builds a Server directly (the driver needs the *Server,
// not just its HTTP surface) and serves it for the test's lifetime.
func newScvTestServer(t *testing.T, cfg Config) (*Server, *httptest.Server) {
	t.Helper()
	if cfg.Static == nil {
		cfg.Static = fstest.MapFS{}
	}
	if cfg.Logger.GetLevel() == zerolog.NoLevel {
		cfg.Logger = zerolog.Nop()
	}
	s := New(cfg)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

// fakeIndexScv masquerades as a successful scv run: it emits a done
// job_result pointing at docsDir and exits 0.
func fakeIndexScv(t *testing.T, docsDir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "scv")
	events := map[string]any{
		"id": "j_t", "seq": 1, "type": "job_result", "stage": "done",
		"detail": map[string]any{
			"state": "done", "output_dir": docsDir,
			"docs": []string{filepath.Join(docsDir, "SUMMARY.md")},
		},
	}
	line, _ := json.Marshal(events)
	script := "#!/bin/sh\ncat <<'EOF'\n" + string(line) + "\nEOF\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func newScvTestDriver(srv *Server) *scvIdleDriver {
	d := &scvIdleDriver{
		srv:      srv,
		lastBusy: map[string]time.Time{},
		running:  map[string]bool{},
		lastRun:  map[string]*scvRunSum{},
	}
	srv.scvIdle = d
	return d
}

// Given the idle driver driven end to end with a fake scv binary (idle
// indexing on, one-minute delay),
// When ticks run over a workspace first seen quiet, then backdated past
// the delay, then immediately again after the run,
// Then the first tick fires nothing (the workspace owes the full window),
// the backdated tick runs the index whose done summary and two memories
// land in the status snapshot and the memory engine, and the finished run
// re-arms the quiet window (no immediate re-fire).
func TestScvIdleDriverQuietWindowAndRun(t *testing.T) {
	ws := t.TempDir()
	docsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(docsDir, "SUMMARY.md"), []byte("# s\nsummary"), 0o644); err != nil {
		t.Fatal(err)
	}
	scvHome := t.TempDir()

	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := settings.Default()
	cfg.ScvIdleIndex = true
	cfg.ScvIdleDelay = 1 // one minute
	cfg.ScvBin = fakeIndexScv(t, docsDir)
	cfg.ScvHome = scvHome
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	mem := memory.NewInMemory()
	t.Cleanup(func() { _ = mem.Close() })
	srv, _ := newScvTestServer(t, Config{Settings: st, WorkDir: ws, MemoryEngine: mem})
	d := newScvTestDriver(srv)
	ctx := t.Context()

	// Tick one: the workspace is first seen quiet — it owes the full
	// window, nothing runs.
	d.tick(ctx)
	waitFor(t, time.Second, func() bool { return len(d.scvIndexSnapshot()) == 0 })
	if got := d.scvIndexSnapshot(); len(got) != 0 {
		t.Fatalf("first tick fired: %+v", got)
	}

	// Backdate the quiet stamp past the delay: the next tick fires, the
	// run completes, the summary and the memories land.
	d.mu.Lock()
	d.lastBusy[ws] = time.Now().Add(-2 * time.Minute)
	d.mu.Unlock()
	d.tick(ctx)
	var sum scvRunSum
	waitFor(t, 5*time.Second, func() bool {
		got := d.scvIndexSnapshot()
		if len(got) == 1 && got[0].State == scvidx.StateDone {
			sum = got[0]
			return true
		}
		return false
	})
	if sum.Stored != 2 { // SUMMARY document + manifest
		t.Fatalf("summary = %+v", sum)
	}

	hits, err := mem.List(ctx, ws, "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	scv := 0
	for _, h := range hits {
		if h.Source == scvidx.SourceTag {
			scv++
		}
	}
	if scv != 2 {
		t.Fatalf("injected memories = %d, want 2", scv)
	}

	// The finished run re-armed the quiet window: an immediate tick must
	// not fire again.
	d.tick(ctx)
	waitFor(t, time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return !d.running[ws]
	})
	d.mu.Lock()
	busy := d.running[ws]
	d.mu.Unlock()
	if busy {
		t.Fatal("immediate re-fire after a finished run")
	}
}

// Given a tracked workspace and the idle-index setting turned off
// mid-flight,
// When the driver ticks,
// Then its bookkeeping is cleared (no entries kept for the off switch).
func TestScvIdleDriverSwitchOff(t *testing.T) {
	ws := t.TempDir()
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := settings.Default()
	cfg.ScvIdleIndex = true
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	srv, _ := newScvTestServer(t, Config{Settings: st, WorkDir: ws})
	d := newScvTestDriver(srv)
	d.mu.Lock()
	d.lastBusy[ws] = time.Now().Add(-time.Hour)
	d.mu.Unlock()

	cfg.ScvIdleIndex = false
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	d.tick(t.Context())
	d.mu.Lock()
	stamped := len(d.lastBusy)
	d.mu.Unlock()
	if stamped != 0 {
		t.Fatalf("off switch kept %d bookkeeping entries", stamped)
	}
}

// Given the four scv settings keys through the settings HTTP surface,
// When they are PUT on, PUT off, and GET,
// Then the store loads the on-values, the explicit bool false persists, the
// GET payload carries the keys, and the status block stays absent without a
// driver.
func TestScvSettingsAPIRoundtrip(t *testing.T) {
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Save(settings.Default()); err != nil {
		t.Fatal(err)
	}
	_, ts := newScvTestServer(t, Config{Settings: st})

	status, body := putSettings(t, ts, `{"scv_idle_index":true,"scv_idle_delay":30,"scv_bin":"/opt/scv","scv_home":"/var/scv"}`)
	if status != http.StatusOK {
		t.Fatalf("PUT status = %d body %v", status, body)
	}
	loaded := st.Load()
	if !loaded.ScvIdleIndex || loaded.ScvIdleDelay != 30 || loaded.ScvBin != "/opt/scv" || loaded.ScvHome != "/var/scv" {
		t.Fatalf("loaded = %+v", loaded)
	}

	// Turning it off persists (the bool writes explicitly).
	status, body = putSettings(t, ts, `{"scv_idle_index":false}`)
	if status != http.StatusOK {
		t.Fatalf("PUT off status = %d body %v", status, body)
	}
	if st.Load().ScvIdleIndex {
		t.Fatal("false did not persist")
	}

	// The GET payload carries the keys.
	resp, err := http.Get(ts.URL + "/api/settings")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload struct {
		ScvIdleIndex bool   `json:"scv_idle_index"`
		ScvIdleDelay int    `json:"scv_idle_delay"`
		ScvBin       string `json:"scv_bin"`
		ScvHome      string `json:"scv_home"`
		ScvIndex     []any  `json:"scv_index"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.ScvIdleIndex || payload.ScvIdleDelay != 30 || payload.ScvBin != "/opt/scv" || payload.ScvHome != "/var/scv" {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.ScvIndex != nil {
		t.Fatal("status block without a driver")
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			return // the caller's follow-up assertion reports the failure
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var _ = context.Background
