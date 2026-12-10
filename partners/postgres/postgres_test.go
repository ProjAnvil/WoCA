package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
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

// TestSaverRoundTripOnPostgres runs the persistence contract against a real
// postgres (the house pattern: set WOCA_PG_TEST_DSN — any database on the
// server; this test creates and drops its own throwaway database):
//
//	WOCA_PG_TEST_DSN=postgres://woca:woca@127.0.0.1:5432/woca?sslmode=disable \
//	  go test ./partners/postgres -run TestSaverRoundTripOnPostgres -v
func TestSaverRoundTripOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("WOCA_PG_TEST_DSN")
	if baseDSN == "" {
		t.Skip("WOCA_PG_TEST_DSN not set")
	}
	ctx := t.Context()

	admin, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	dbName := fmt.Sprintf("woca_p7_%d", os.Getpid())
	_, _ = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+dbName)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+dbName); err != nil {
		t.Fatalf("create db: %v", err)
	}
	defer func() { _, _ = admin.ExecContext(ctx, "DROP DATABASE "+dbName) }()

	dsn := strings.Replace(baseDSN, "/woca?", "/"+dbName+"?", 1)
	if !strings.Contains(dsn, dbName) { // path form without query
		dsn = strings.TrimSuffix(baseDSN, "/woca") + "/" + dbName
	}
	s, err := Saver(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := s.(interface{ Close() }); ok {
		defer c.Close()
	}

	cp := lgcheckpoint.Checkpoint{
		V: 1, ID: lgcheckpoint.NewID(1), TS: time.Now(),
		ChannelValues: map[string]any{"messages": []string{"pg", "roundtrip"}},
	}
	stored, err := s.Put(ctx, lgcheckpoint.Config{ThreadID: "t-pg"}, cp,
		lgcheckpoint.Metadata{Source: "loop", Step: 0, RunID: "run-pg"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CheckpointID == "" {
		t.Fatal("Put returned no checkpoint id")
	}
	got, err := s.GetTuple(ctx, lgcheckpoint.Config{ThreadID: "t-pg"})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Metadata.RunID != "run-pg" {
		t.Fatalf("tuple = %+v, %v", got, err)
	}
	if msgs, _ := got.Checkpoint.ChannelValues["messages"].([]string); len(msgs) != 2 {
		t.Fatalf("values = %+v", got.Checkpoint.ChannelValues)
	}
	if err := s.DeleteThread(ctx, "t-pg"); err != nil {
		t.Fatal(err)
	}

	// The setup-failure branch: a read-only session connects fine but
	// cannot create the lgcp schema, so Saver must surface the migration
	// error (and close the pool) instead of returning a broken saver.
	roDSN := dsn + "&options=-c%20default_transaction_read_only%3Don"
	if _, err := Saver(ctx, roDSN); err == nil {
		t.Fatal("read-only setup accepted")
	}
}
