package runstate

// Gap tests: validation rejections, the postgres tenant-tx prologue over a
// sqlite stand-in, and read accessor branches the lifecycle suites miss.

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/platform/tenancy"
	"github.com/projanvil/woca/internal/wocadb"
)

// Given a nil database handle, When New runs, Then it is rejected with an
// error.
func TestNewRejectsNilDB(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("nil database should be rejected")
	}
}

// Given a ledger, When PutEvent, Enqueue, Claim, Append and Start are
// called with invalid inputs (empty kind, missing run/session/worker ids),
// Then each call is rejected with an error.
func TestLedgerValidationErrors(t *testing.T) {
	l := openLedger(t)
	ctx := context.Background()

	if err := l.PutEvent(ctx, "r", 1, "", "{}"); err == nil {
		t.Fatal("empty event kind should be rejected")
	}
	if err := l.Enqueue(ctx, Run{RunID: "", SessionID: "s"}); err == nil {
		t.Fatal("Enqueue without run id should be rejected")
	}
	if err := l.Enqueue(ctx, Run{RunID: "r", SessionID: ""}); err == nil {
		t.Fatal("Enqueue without session id should be rejected")
	}
	if _, err := l.Claim(ctx, "", time.Minute); err == nil {
		t.Fatal("Claim without worker id should be rejected")
	}
	if _, err := l.Append(ctx, "r", Event{Kind: ""}); err == nil {
		t.Fatal("Append without kind should be rejected")
	}
	if err := l.Start(ctx, Run{RunID: "", SessionID: "s"}, "w", time.Minute); err == nil {
		t.Fatal("Start without run id should be rejected")
	}
}

// Given a started run with two appended events, When Row queries an
// existing and an unknown id, Then the hit returns the running row with
// its owner and the miss reports not-found; When Replay uses a limit of
// 0, Then the default cap applies and returns everything.
func TestRowAndReplayAccessors(t *testing.T) {
	l := openLedger(t)
	ctx := context.Background()
	if err := l.Start(ctx, Run{RunID: "r1", SessionID: "s1"}, "w1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, "r1", Event{Kind: "note", Payload: "p1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, "r1", Event{Kind: "note", Payload: "p2"}); err != nil {
		t.Fatal(err)
	}

	run, ok, err := l.Row(ctx, "r1")
	if err != nil || !ok || run.RunID != "r1" || run.Status != StatusRunning || run.Owner != "w1" {
		t.Fatalf("Row = %+v %v %v", run, ok, err)
	}
	_, ok, err = l.Row(ctx, "ghost")
	if err != nil || ok {
		t.Fatalf("Row miss = %v %v %v", run, ok, err)
	}

	// limit <= 0 falls back to the default cap and returns everything.
	evs, err := l.Replay(ctx, "r1", 0, 0)
	if err != nil || len(evs) != 2 {
		t.Fatalf("Replay default limit = %v %v", evs, err)
	}
}

// Given a session already running a run, When Start runs a second run on
// it, Then the unique constraint surfaces as ErrActiveRun.
func TestStartDuplicateSessionSurfacesConstraint(t *testing.T) {
	l := openLedger(t)
	ctx := context.Background()
	if err := l.Start(ctx, Run{RunID: "r1", SessionID: "s1"}, "w1", time.Minute); err != nil {
		t.Fatal(err)
	}
	err := l.Start(ctx, Run{RunID: "r2", SessionID: "s1"}, "w1", time.Minute)
	if !errors.Is(err, ErrActiveRun) {
		t.Fatalf("duplicate Start = %v", err)
	}
}

// Given a ledger over a closed sqlite database, When Claim runs, Then the
// claim transaction surfaces the pool error.
func TestClaimOnClosedDB(t *testing.T) {
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(context.Background(), "w1", time.Minute); err == nil {
		t.Fatal("Claim on a closed DB should fail")
	}
}

// Given a postgres-dialect ledger over sqlite, When the tenant-carrying
// PutEvent/Replay/Row paths run, Then the tenant transaction prologue
// surfaces both failures: BeginTx on a closed pool, and the set_config
// rejection (sqlite has no such function).
func TestTenantTxPrologue(t *testing.T) {
	newPg := func(t *testing.T) (*Ledger, *wocadb.DB) {
		t.Helper()
		db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "pg.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		l := &Ledger{db: db, dialect: wocadb.DialectPostgres, now: time.Now}
		return l, db
	}
	tenant := tenancy.NewContext(context.Background(), tenancy.Context{TenantID: "t1", UserID: "u1"})

	t.Run("closed pool", func(t *testing.T) {
		l, db := newPg(t)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := l.PutEvent(tenant, "r", 1, "k", "p"); err == nil {
			t.Fatal("PutEvent with failed BeginTx should error")
		}
		if _, err := l.Replay(tenant, "r", 0, 1); err == nil {
			t.Fatal("Replay with failed BeginTx should error")
		}
		if _, _, err := l.Row(tenant, "r"); err == nil {
			t.Fatal("Row with failed BeginTx should error")
		}
	})

	t.Run("set_config unsupported", func(t *testing.T) {
		l, _ := newPg(t)
		if err := l.PutEvent(tenant, "r", 1, "k", "p"); err == nil {
			t.Fatal("PutEvent without the tenant GUC should error")
		}
		if _, err := l.Replay(tenant, "r", 0, 1); err == nil {
			t.Fatal("Replay without the tenant GUC should error")
		}
		if _, _, err := l.Row(tenant, "r"); err == nil {
			t.Fatal("Row without the tenant GUC should error")
		}
	})
}

// Given sqlite and postgres dialect ledgers, When the placeholder helper
// renders positions, Then sqlite yields "?" and postgres yields "$n".
func TestPlaceholderDialects(t *testing.T) {
	sqlite := &Ledger{dialect: wocadb.DialectSQLite}
	if got := sqlite.ph(0); got != "?" {
		t.Fatalf("sqlite ph = %q", got)
	}
	pg := &Ledger{dialect: wocadb.DialectPostgres}
	if got := pg.ph(2); got != "$3" {
		t.Fatalf("postgres ph = %q", got)
	}
}

// Given nil, sqlite/postgres unique-violation messages, and an unrelated
// error, When isUniqueViolation classifies them, Then only the violation
// strings report true.
func TestIsUniqueViolation(t *testing.T) {
	if isUniqueViolation(nil) {
		t.Fatal("nil error is not a violation")
	}
	for _, msg := range []string{
		"UNIQUE constraint failed: runs.run_id",
		"duplicate key value violates unique constraint \"runs_pkey\"",
		"pq: 23505",
	} {
		if !isUniqueViolation(errString(msg)) {
			t.Fatalf("%q should be a violation", msg)
		}
	}
	if isUniqueViolation(errString("no such table")) {
		t.Fatal("unrelated error misclassified")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
