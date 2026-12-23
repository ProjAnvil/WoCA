package agent

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	coretools "github.com/projanvil/langchain-golang/core/tools"
)

// TestMaybeRefreshToolsNonBlocking (fake slow MCP): given a refreshTools
// hook that blocks until released,
// When maybeRefreshTools runs, then runs again within the TTL,
// Then the tool round must not block — it returns immediately — the first
// refresh completes in the background (singleflight stores refreshLast on
// arrival), and no second refresh triggers within the TTL.
func TestMaybeRefreshToolsNonBlocking(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	a := newRunAgent(t, t.TempDir(), nil) // runws_test.go:19 helper
	a.refreshTools = func(ctx context.Context) []coretools.Tool {
		calls.Add(1)
		<-release
		return nil
	}

	done := make(chan struct{})
	go func() { a.maybeRefreshTools(t.Context()); close(done) }()
	select {
	case <-done: // must return immediately, not blocked by refreshTools
	case <-time.After(2 * time.Second):
		t.Fatal("maybeRefreshTools blocked on slow refresh")
	}
	close(release)
	// calls==1 alone is observable before the refresh finishes (the hook
	// increments on entry); refreshLast is stored only after the singleflight
	// result arrives, so waiting on both waits for actual completion.
	waitFor(t, 2*time.Second, func() bool {
		return calls.Load() == 1 && a.refreshLast.Load() != 0
	}, "first refresh completes")

	// Within the TTL: not triggered again
	a.maybeRefreshTools(t.Context())
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls within TTL = %d, want 1", n)
	}
}

// TestRefreshToolsNowBypassesTTL: given two immediate RefreshToolsNow
// calls,
// When both run,
// Then the TTL is bypassed — 2 hook calls (still deduplicated against
// in-flight refreshes by the singleflight).
func TestRefreshToolsNowBypassesTTL(t *testing.T) {
	var calls atomic.Int32
	a := newRunAgent(t, t.TempDir(), nil)
	a.refreshTools = func(ctx context.Context) []coretools.Tool { calls.Add(1); return nil }
	a.RefreshToolsNow(t.Context())
	a.RefreshToolsNow(t.Context())
	if n := calls.Load(); n != 2 {
		t.Fatalf("RefreshToolsNow calls = %d, want 2 (TTL bypassed)", n)
	}
}

// TestMaybeRefreshToolsFlightTimeout: given a hung MCP client (no internal
// timeout) and a shortened flight timeout,
// When maybeRefreshTools starts the flight and a synchronous
// RefreshToolsNow joins the same singleflight key,
// Then background flights must have a timeout — the hung hook is released
// by it, the joined caller is not blocked forever, and the flight completes.
func TestMaybeRefreshToolsFlightTimeout(t *testing.T) {
	old := refreshFlightTimeout
	refreshFlightTimeout = 50 * time.Millisecond
	defer func() { refreshFlightTimeout = old }()
	a := newRunAgent(t, t.TempDir(), nil)
	unblocked := make(chan struct{})
	a.refreshTools = func(ctx context.Context) []coretools.Tool {
		<-ctx.Done() // hangs forever: only the flight timeout can release it
		close(unblocked)
		return nil
	}
	a.maybeRefreshTools(t.Context())
	// The synchronous path joins the in-flight hung flight: it must be
	// released by the same timeout, not blocked forever.
	nowDone := make(chan struct{})
	go func() { a.RefreshToolsNow(t.Context()); close(nowDone) }()
	select {
	case <-unblocked:
	case <-time.After(2 * time.Second):
		t.Fatal("hung refresh hook was never released by the flight timeout")
	}
	select {
	case <-nowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("RefreshToolsNow permanently blocked on the hung flight")
	}
	waitFor(t, 2*time.Second, func() bool { return a.refreshLast.Load() != 0 },
		"flight completes after timeout")
}
