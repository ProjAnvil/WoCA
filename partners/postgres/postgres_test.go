package postgres

import (
	"context"
	"testing"
	"time"
)

// TestSaverRejectsUnreachableDSN pins the error surface: a dead endpoint
// fails construction with the connection error (no silent fallback to an
// unpersisted saver).
func TestSaverRejectsUnreachableDSN(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := Saver(ctx, "postgres://u:p@127.0.0.1:1/none?sslmode=disable"); err == nil {
		t.Fatal("unreachable DSN accepted")
	}
}

// TestWithLgcpSchema pins the DSN rewriting for both postgres spellings.
func TestWithLgcpSchema(t *testing.T) {
	cases := map[string]string{
		"postgres://h/db":                 "postgres://h/db?search_path=lgcp",
		"postgres://h/db?sslmode=disable": "postgres://h/db?sslmode=disable&search_path=lgcp",
		"host=h database=d":               "host=h database=d search_path=lgcp",
		"weird":                           "weird",
	}
	for dsn, want := range cases {
		if got := withLgcpSchema(dsn); got != want {
			t.Errorf("withLgcpSchema(%q) = %q, want %q", dsn, got, want)
		}
	}
}
