package wocadb

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// Given a fresh sqlite target, When Open runs, Then the settings, secrets,
// checkpoints, and memory tables exist and the dialect is sqlite.
func TestOpenSQLiteCreatesSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := Open("sqlite:" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, table := range []string{"settings", "secrets", "checkpoints", "memory"} {
		var name string
		if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	if db.Dialect != DialectSQLite {
		t.Fatalf("dialect = %q, want sqlite", db.Dialect)
	}
}

// Given an empty target and a temp HOME, When Open runs, Then the
// database lands at $HOME/.woca/woca.db.
func TestOpenDefaultUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	db, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	want := filepath.Join(home, ".woca", "woca.db")
	if db.Path != want {
		t.Fatalf("path = %q, want %q", db.Path, want)
	}
}

// Given the disabled target "none", When Open runs, Then it yields nil
// with no error, and Disabled classifies "off" as disabled but not a real
// target string.
func TestOpenDisabled(t *testing.T) {
	db, err := Open("none")
	if err != nil || db != nil {
		t.Fatalf("Open(none) = %v, %v; want nil, nil", db, err)
	}
	if !Disabled("off") || Disabled("sqlite:x") {
		t.Fatal("Disabled misclassifies targets")
	}
}

// Given a postgres DSN with user and password, When summarizeDSN runs,
// Then the credentials are stripped from the display string.
func TestSummarizeDSNHidesCredentials(t *testing.T) {
	got := summarizeDSN("postgres://user:secret@host.example:5432/woca")
	want := "postgres://host.example:5432/woca"
	if got != want {
		t.Fatalf("summarizeDSN = %q, want %q", got, want)
	}
}

// Given the blank imports in this package, When sql.Drivers is consulted,
// Then both the sqlite and pgx drivers are registered.
func TestSQLDriverRegistered(t *testing.T) {
	drivers := sql.Drivers()
	found := map[string]bool{}
	for _, d := range drivers {
		found[d] = true
	}
	if !found["sqlite"] {
		t.Fatal("sqlite driver not registered")
	}
	if !found["pgx"] {
		t.Fatal("pgx driver not registered")
	}
}

// Given sqlite paths (relative and absolute) and the postgres,
// postgresql, and pg URL schemes, When parseTarget runs, Then sqlite
// forms yield the sqlite dialect with a concrete path and URL forms yield
// the postgres dialect.
func TestParseTargetVariants(t *testing.T) {
	cases := []struct {
		target             string
		wantDialect        Dialect
		wantSQLiteLikePath bool
		wantPostgres       bool
	}{
		{"file.db", DialectSQLite, true, false},
		{"/abs/path/x.db", DialectSQLite, true, false},
		{"postgres://u@h/db", DialectPostgres, false, true},
		{"postgresql://u@h/db", DialectPostgres, false, true},
		{"pg://u@h/db", DialectPostgres, false, true},
	}
	for _, c := range cases {
		dialect, _, path := parseTarget(c.target)
		if dialect != c.wantDialect {
			t.Errorf("parseTarget(%q) dialect = %v", c.target, dialect)
		}
		if c.wantSQLiteLikePath && path == "" {
			t.Errorf("parseTarget(%q) path empty", c.target)
		}
	}
}

// Given the target forms (bare path, sqlite: scheme, "none"), a blocked
// path, and no HOME, When Open/DefaultDir/Now run, Then each form opens
// or declines correctly, a sqlite path under a regular file fails at
// directory creation, DefaultDir degrades to the relative ".woca", and Now
// returns a plausible millisecond clock.
func TestOpenVariantsAndNow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Plain relative name resolves next to the temp cwd; use absolute paths.
	p := filepath.Join(home, "a.db")
	db, err := Open(p)
	if err != nil || db == nil {
		t.Fatalf("Open = %v %v", db, err)
	}
	if db.Dialect != DialectSQLite || db.Path != p {
		t.Fatalf("db = %+v", db)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// The sqlite: scheme form.
	db2, err := Open("sqlite:" + p)
	if err != nil || db2.Path != p {
		t.Fatalf("scheme form = %+v %v", db2, err)
	}
	db2.Close()

	// Disabled targets.
	if db3, err := Open("none"); err != nil || db3 != nil {
		t.Fatalf("none = %v %v", db3, err)
	}

	// A sqlite path under a regular file fails at directory creation.
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(blocker, "x.db")); err == nil {
		t.Fatal("expected dir creation failure")
	}

	// DefaultDir without HOME is empty; Now is a positive millisecond clock.
	t.Setenv("HOME", "")
	if got := DefaultDir(); got != ".woca" {
		t.Fatalf("DefaultDir = %q", got)
	}
	if Now() < 1_700_000_000_000 {
		t.Fatalf("Now = %d", Now())
	}
}
