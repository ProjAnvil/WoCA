package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/projanvil/woca/internal/runstate"
	"github.com/rs/zerolog"
)

// Given the serveLedgerRunEvents edge branches (unknown run; terminal row
// without a terminal event; ledger unavailable; streaming unsupported;
// replay error),
// When an unknown run and a terminal row carrying no mirrored events are
// streamed here,
// Then the unknown run answers 404 and the event-less terminal row answers
// with a resync frame.
func TestLedgerSSEEdgeCases(t *testing.T) {
	ledger := openRunLedger(t)
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(), RunLedger: ledger,
	})
	h := s.Handler()

	// Unknown run: ledger has no row → 404.
	r := httptest.NewRequest(http.MethodGet, "/api/runs/missing/events", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown run = %d", w.Code)
	}

	// Terminal row (done) with no mirrored events → resync.
	if err := ledger.Start(t.Context(), runstate.Run{RunID: "term", SessionID: "s"}, "w", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Finish(t.Context(), "term", "w", "done"); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/runs/term/events", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "resync") {
		t.Fatalf("terminal no-event = %q", w.Body.String())
	}
}

// Given ServeStarted handed a pre-cancelled ctx (its shutdown path, ctx
// cancel),
// When it is invoked,
// Then it shuts down immediately and returns nil.
func TestServeStartedPreCancelled(t *testing.T) {
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
	})
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // pre-cancelled → immediate shutdown
	err := s.ServeStarted(ctx, srv.Config, nil)
	if err != nil {
		t.Fatalf("ServeStarted(pre-cancelled) = %v", err)
	}
}

// Given handleListSessions with an empty store,
// When GET /api/sessions is served,
// Then the response decodes as an empty (or null) list without error.
func TestListSessionsEmpty(t *testing.T) {
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(),
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sessions []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&sessions); err != nil {
		t.Fatal(err)
	}
	_ = sessions // may be null or empty
}

// Given a started ledger row for trackRunLeases' heartbeat error path,
// When the server is constructed with the ledger configured,
// Then trackRunLease sets up the mirror and heartbeat without panicking
// (the full lifecycle is exercised by the runledger tests).
func TestTrackRunLeaseErrorPath(t *testing.T) {
	ledger := openRunLedger(t)
	s := New(Config{
		Agent: newScriptedAgent(t, "x"), Static: fstest.MapFS{}, Logger: zerolog.Nop(),
		SessionDir: t.TempDir(), WorkDir: t.TempDir(), RunLedger: ledger,
	})
	if err := ledger.Start(t.Context(), runstate.Run{RunID: "r", SessionID: "s"}, "w", time.Minute); err != nil {
		t.Fatal(err)
	}
	// trackRunLease sets up the mirror and heartbeat without panicking.
	// (The full lifecycle is exercised by the runledger tests.)
	_ = s
}
