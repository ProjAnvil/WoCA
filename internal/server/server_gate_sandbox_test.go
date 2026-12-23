package server

// The dynamic RunsOffHost gate (design §3.5 / §4.5 / §10.2 M-3): the run
// surface stays open to remote tenants only while a sandbox backend is
// enabled, and a queued run is admitted only while a live sandbox-capable
// executor acks (the worker role no longer qualifies — the EE execution
// plane is the executor). Otherwise: 403 (no sandbox) / 503 (no capable
// executor).

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

func newGateServer(t *testing.T, runsOffHost bool, sandboxEnabled func() bool) (*Server, *wocadb.DB) {
	t.Helper()
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger, err := runstate.New(db)
	if err != nil {
		t.Fatal(err)
	}
	var se func() bool
	if sandboxEnabled != nil {
		se = sandboxEnabled
	}
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: nil, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
		RunLedger: ledger, DispatchToQueue: true, RunsOffHost: runsOffHost,
		RunStateDB:     db,
		SandboxEnabled: se,
		Auth:           tenantProvider{tenant: "tenant-remote"},
	})
	return s, db
}

// ackService writes one ack row with the given role, age and capabilities.
func ackService(t *testing.T, db *wocadb.DB, role string, ageMs int64, capabilities string) {
	t.Helper()
	if err := db.SetConfigAck(wocadb.ConfigAck{
		ServiceID: role + "-1", Role: role, Generation: "g1",
		Capabilities: capabilities, UpdatedAt: wocadb.Now() - ageMs,
	}); err != nil {
		t.Fatal(err)
	}
}

// Given the dynamic RunsOffHost gate (design §3.5/§4.5/§10.2 M-3) driven as
// a matrix over offHost, sandbox-enabled, and executor-ack combinations,
// When a remote tenant posts /api/runs,
// Then the run surface stays 403 local-gated or fail-closed without a
// sandbox, 503 without a live sandbox-capable executor ack (stale,
// capability-less, or the worker role — only executor acks count), and 200
// once a live executor with sandbox capability acks.
func TestSandboxGateMatrix(t *testing.T) {
	cases := []struct {
		name           string
		offHost        bool
		sandboxEnabled func() bool
		ackRole        string // "" = no ack row
		ackAgeMs       int64
		ackCaps        string
		want           int
	}{
		{"no offHost stays local-gated", false, nil, "", -1, "", http.StatusForbidden},
		{"offHost without sandbox is fail-closed", true, nil, "", -1, "", http.StatusForbidden},
		{"offHost with disabled sandbox is fail-closed", true, func() bool { return false }, "", -1, "", http.StatusForbidden},
		{"sandbox but no executor ack yields 503", true, func() bool { return true }, "", -1, "", http.StatusServiceUnavailable},
		{"stale executor ack yields 503", true, func() bool { return true }, "executor", 30_000, "sandbox", http.StatusServiceUnavailable},
		{"live executor with sandbox capability admits", true, func() bool { return true }, "executor", 5_000, "sandbox", http.StatusOK},
		{"live executor without sandbox capability yields 503", true, func() bool { return true }, "executor", 5_000, "", http.StatusServiceUnavailable},
		// The worker role no longer satisfies the gate: only executor acks
		// count (spec §3.5), even when the worker advertises sandbox.
		{"live worker with sandbox capability yields 503", true, func() bool { return true }, "worker", 5_000, "sandbox", http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, db := newGateServer(t, tc.offHost, tc.sandboxEnabled)
			if tc.ackRole != "" {
				ackService(t, db, tc.ackRole, tc.ackAgeMs, tc.ackCaps)
			}
			srv := httptest.NewServer(s.Handler())
			defer srv.Close()

			resp := dispatchPost(t, srv.URL, "s-gate", "hello")
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("POST /api/runs = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

// Given a live executor ack whose config_acks read now fails (closed
// database) — an off-host run is never queued on an unknown executor state,
// When a remote tenant posts /api/runs,
// Then the gate fails closed with 503.
func TestSandboxGateAckReadFailure(t *testing.T) {
	s, db := newGateServer(t, true, func() bool { return true })
	ackService(t, db, "executor", 5_000, "sandbox")
	if err := db.Close(); err != nil { // the ack read now fails
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	resp := dispatchPost(t, srv.URL, "s-gate-readfail", "hello")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/runs = %d, want %d", resp.StatusCode, http.StatusServiceUnavailable)
	}
}

// Given a remote-tenant session whose workspace cannot be bound (the
// binding proxy unreachable at enqueue time — a legacy session with no
// recorded binding, or the proxy dropped between create and run),
// When POST /api/runs tries to backfill the binding before dispatch,
// Then it never dispatches unbound: the fail-closed sandbox gate family
// answers 503.
func TestSandboxGateBindingUnavailableFailsClosed(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unreachable", http.StatusBadGateway)
	}))
	url := dead.URL
	dead.Close()

	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "bindgate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SetConfigAck(wocadb.ConfigAck{
		ServiceID: "exec-1", Role: "executor", Generation: "g1",
		Capabilities: "sandbox", Addr: "10.0.0.9:8080", UpdatedAt: wocadb.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	ledger, err := runstate.New(db)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: nil, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
		RunLedger: ledger, DispatchToQueue: true, RunsOffHost: true,
		RunStateDB:      db,
		SandboxEnabled:  func() bool { return true },
		SandboxEndpoint: func() string { return url },
		Auth:            tenantProvider{tenant: "tenant-remote"},
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	// The session carries no binding (never created through the binding
	// path), so the enqueue must backfill — and the dead proxy fails it.
	resp := dispatchPost(t, srv.URL, "s-bindgate", "hello")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/runs with unbindable workspace = %d, want 503", resp.StatusCode)
	}
}
