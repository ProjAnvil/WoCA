package engine

import (
	"context"
	"testing"
	"time"
)

// Given a live engine, When BindSession runs with a complete origin, Then
// the session rekeys onto the origin's thread; a half-specified origin is
// refused with an error naming the missing fields, never silently bound.
func TestBindSessionOrigin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	srv := fakeAnthropic(t)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	eng, err := New(ctx,
		WithProvider("anthropic"),
		WithModel("claude-sonnet-4-5"),
		WithAPIKey("test-key"),
		WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	s, err := eng.BindSession(ctx, SessionOrigin{RunID: "run-1", CallID: "call-1", Thread: "wf-run-1-reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.ID() != "wf-run-1-reviewer" {
		t.Fatalf("session id = %q, want the origin thread", s.ID())
	}

	for _, bad := range []SessionOrigin{
		{RunID: "r", CallID: "c"},  // no Thread
		{RunID: "r", Thread: "t"},  // no CallID
		{CallID: "c", Thread: "t"}, // no RunID
	} {
		if _, err := eng.BindSession(ctx, bad); err == nil {
			t.Errorf("BindSession(%+v) should fail", bad)
		}
	}
}
