package runws

import (
	"testing"
)

// Given a workspace path injected with With, When From reads it back,
// Then the path round-trips with ok.
func TestWithFrom(t *testing.T) {
	ctx := With(t.Context(), "/ws/ladyM")
	ws, ok := From(ctx)
	if !ok || ws != "/ws/ladyM" {
		t.Fatalf("From = %q, %v; want /ws/ladyM, true", ws, ok)
	}
}

// Given an empty workspace path, When With decorates, Then the context
// is returned unchanged and From on it reports false.
func TestEmptyIsNoOp(t *testing.T) {
	base := t.Context()
	if got := With(base, ""); got != base {
		t.Fatal("With(\"\") must return the ctx unchanged")
	}
	if _, ok := From(base); ok {
		t.Fatal("From on undecorated ctx must report false")
	}
}

// Given a nil context, When From reads it,
// Then it returns empty with ok=false instead of panicking.
func TestNilContext(t *testing.T) {
	//nolint:staticcheck // SA1012: intentionally verifying nil-context tolerance
	if ws, ok := From(nil); ok || ws != "" {
		t.Fatalf("From(nil) = %q, %v; want \"\", false", ws, ok)
	}
}
