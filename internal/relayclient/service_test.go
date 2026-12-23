package relayclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }
func newGetRequest(path string) *http.Request { return httptest.NewRequest(http.MethodGet, path, nil) }
func contains(s, sub string) bool             { return strings.Contains(s, sub) }

// Given a service with saved config pointing at a fake relay, When Run
// starts and Disconnect is later called, Then the tunnel polls, reports
// connected/configured with the key prefix, and disconnect clears
// connected.
func TestServiceRunStartsAndStopsTunnel(t *testing.T) {
	relay := newFakeRelay(t)
	st := openTestSettings(t)
	if err := SaveConfig(st, relay.srv.URL, "wcr_test"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	svc.SetHandler(http.NotFoundHandler())
	ctx := t.Context()
	go svc.Run(ctx, st, testLogger())

	waitFor(t, "first poll", func() bool { return relay.polls.Load() > 0 })
	if got := svc.Status(); !got.Connected || !got.Configured || got.KeyPrefix != "wcr_test" {
		t.Fatalf("status: %+v", got)
	}
	svc.Disconnect()
	waitFor(t, "disconnect", func() bool { return !svc.Status().Connected })
}

// Given a fresh service with no config, When Status is read, Then it
// reports neither configured nor connected.
func TestServiceStatusWithoutConfig(t *testing.T) {
	svc := NewService()
	if got := svc.Status(); got.Configured || got.Connected {
		t.Fatalf("zero-config status: %+v", got)
	}
}

// Given a service whose settings hold no relay config, When Run executes,
// Then it returns promptly as a no-op.
func TestServiceRunWithoutConfigIsNoop(t *testing.T) {
	st := openTestSettings(t)
	svc := NewService()
	svc.SetSettings(st)
	svc.SetHandler(http.NotFoundHandler())
	done := make(chan struct{})
	go func() {
		svc.Run(context.Background(), st, testLogger())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("unconfigured Run did not return (must be a no-op)")
	}
}

// Given a service with saved config, When the status handler serves a
// request, Then it answers 200 JSON with configured true and the key
// prefix.
func TestServiceStatusHandler(t *testing.T) {
	st := openTestSettings(t)
	if err := SaveConfig(st, "https://relay.example.com", "wcr_test"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	rec := newRecorder()
	svc.StatusHandler().ServeHTTP(rec, newGetRequest("/api/relay/status"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status handler: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`"configured":true`, `"key_prefix":"wcr_test"`} {
		if !contains(body, want) {
			t.Fatalf("status body %s missing %s", body, want)
		}
	}
}

// Given requests carrying the remote marker (forgery-proof: execute()
// strips every X-Woca-* from parked requests before injecting it itself),
// When the status and disconnect handlers serve them, Then both answer
// 403 — the loopback-trust posture (design §3.2/§6.4) keeping a remote
// client from killing the bridge's own tunnel — while a local request
// without the marker still disconnects with 204.
func TestLocalSurfaceRejectsRemote(t *testing.T) {
	svc := NewService()

	remoteGet := newGetRequest("/api/relay/status")
	remoteGet.Header.Set(remoteHeader, "1")
	rec := newRecorder()
	svc.StatusHandler().ServeHTTP(rec, remoteGet)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote status: %d, want 403", rec.Code)
	}

	remotePost := httptest.NewRequest(http.MethodPost, "/api/relay/disconnect", nil)
	remotePost.Header.Set(remoteHeader, "1")
	rec = newRecorder()
	svc.DisconnectHandler().ServeHTTP(rec, remotePost)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote disconnect: %d, want 403", rec.Code)
	}

	// Without the marker the local posture is unchanged.
	rec = newRecorder()
	svc.DisconnectHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/relay/disconnect", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("local disconnect: %d, want 204", rec.Code)
	}
}

// Given Run started before any handler is wired, When no handler arrives
// for 150ms, Then Run is still waiting; once SetHandler lands, Then
// polling begins and status reports connected.
func TestServiceRunWaitsForHandler(t *testing.T) {
	relay := newFakeRelay(t)
	st := openTestSettings(t)
	if err := SaveConfig(st, relay.srv.URL, "wcr_test"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	// Run starts before SetHandler (wiring drift defense): it waits for
	// the handler instead of racing ahead with a nil one.
	ctx := t.Context()
	done := make(chan struct{})
	go func() {
		svc.Run(ctx, st, testLogger())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Run returned before a handler was wired")
	case <-time.After(150 * time.Millisecond):
	}
	svc.SetHandler(http.NotFoundHandler())
	waitFor(t, "first poll after handler wiring", func() bool { return relay.polls.Load() > 0 })
	if got := svc.Status(); !got.Connected {
		t.Fatalf("status after handler wiring: %+v", got)
	}
}

// Given Run waiting for a handler that never arrives, When the context is
// cancelled, Then Run returns instead of waiting forever.
func TestServiceRunHandlerWaitCancel(t *testing.T) {
	st := openTestSettings(t)
	if err := SaveConfig(st, "http://127.0.0.1:1", "wcr_test"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	// No handler ever arrives; the context cancel ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.Run(ctx, st, testLogger())
		close(done)
	}()
	time.Sleep(120 * time.Millisecond) // inside the wait loop
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run stuck in the handler wait after cancel")
	}
}

// Given a saved full-length key, When the service reports status, Then the
// prefix is truncated to its first 8 chars.
func TestServiceStatusTruncatesKeyPrefix(t *testing.T) {
	st := openTestSettings(t)
	if err := SaveConfig(st, "https://relay.example.com", "wcr_abcdefghijklmnop"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	if got := svc.Status(); got.KeyPrefix != "wcr_abcd" {
		t.Fatalf("key prefix %q, want the first 8 chars", got.KeyPrefix)
	}
}

// Given a tunnel whose polls answer 410 revoked, When Run returns
// terminally, Then the last status snapshot still reports the terminal
// state: not connected, revoked with "key revoked", still configured.
func TestServiceStatusAfterTerminalRun(t *testing.T) {
	relay := newFakeRelay(t)
	relay.setPollCode(http.StatusGone) // revoked: terminal
	st := openTestSettings(t)
	if err := SaveConfig(st, relay.srv.URL, "wcr_test"); err != nil {
		t.Fatal(err)
	}
	svc := NewService()
	svc.SetSettings(st)
	svc.SetHandler(http.NotFoundHandler())
	done := make(chan struct{})
	go func() {
		svc.Run(context.Background(), st, testLogger())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("terminal run did not return")
	}
	// The tunnel is gone but its last snapshot still reports the terminal
	// state (the status page reads 'key revoked' after the process stops
	// polling).
	got := svc.Status()
	if got.Connected || !got.Revoked || got.LastError != "key revoked" || !got.Configured {
		t.Fatalf("post-terminal status: %+v", got)
	}
}
