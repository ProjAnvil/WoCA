package wocadb

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Given the postgres dialect driven end to end against a refused loopback
// port, When Open runs, Then it succeeds (pgx opens lazily) and the
// failure surfaces from the first migrate statement — after executing the
// whole postgres statement builder (tenant GUC defaults, lgcp schema,
// ownership policies).
func TestOpenPostgresMigrateConnectFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot reserve loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	db, err := Open(fmt.Sprintf("postgres://woca:woca@127.0.0.1:%d/woca?sslmode=disable&connect_timeout=2", port))
	if err == nil {
		_ = db.Close()
		t.Fatal("Open against refused port should fail at migrate time")
	}
	if !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("error should surface from migrate, got %v", err)
	}
}

// Given a postgres DSN with an invalid port, When Open runs, Then the
// DSN survives sql.Open (pgx parses lazily) and fails on the first
// migrate statement with an invalid-port error.
func TestOpenPostgresBadDSN(t *testing.T) {
	if _, err := Open("postgres://woca@127.0.0.1:notaport/woca"); err == nil {
		t.Fatal("malformed DSN should fail at migrate time")
	} else if !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("want invalid-port error, got %v", err)
	}
}

// Given a sqlite DSN query with an invalid percent-escape ("%zz"), When
// Open runs, Then the escape is rejected when the first connection opens,
// surfacing as a migrate failure naming the URL escape.
func TestOpenSQLiteBadQueryEscape(t *testing.T) {
	if _, err := Open("sqlite:" + filepath.Join(t.TempDir(), "q") + "?_pragma=%zz"); err == nil {
		t.Fatal("invalid percent-escape in DSN query should fail")
	} else if !strings.Contains(err.Error(), "invalid URL escape") {
		t.Fatalf("want URL escape error, got %v", err)
	}
}

// Given the postgres-flavored session state queries run against a closed
// DB masquerading as postgres, When each Exec/Query runs, Then every one
// deterministically fails, covering the error returns and the $N
// placeholder branch.
func TestSessionStatePostgresDialectPaths(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	pg := &DB{DB: db.DB, Dialect: DialectPostgres, Path: db.Path}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := pg.SetSessionState(t.Context(), SessionState{SessionID: "s1", Status: SessionRunning, RunID: "r1", Owner: "p@h", UpdatedAt: Now()}); err == nil {
		t.Fatal("SetSessionState on closed DB should fail")
	}
	if _, err := pg.ClearSessionState(t.Context(), "s1", "r1"); err == nil {
		t.Fatal("ClearSessionState on closed DB should fail")
	}
	if err := pg.DeleteSessionState(t.Context(), "s1"); err == nil {
		t.Fatal("DeleteSessionState on closed DB should fail")
	}
	if _, err := pg.SessionStates(t.Context()); err == nil {
		t.Fatal("SessionStates on closed DB should fail")
	}
}

// Given a row whose updated_at is non-numeric text (SQLite keeps it as
// TEXT under BIGINT affinity), When SessionStates scans it into int64,
// Then the scan fails.
func TestSessionStatesScanError(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "s2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO session_state (session_id, status, run_id, owner, updated_at)
		VALUES ('s', 'running', 'r', 'o', 'not-a-number')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SessionStates(t.Context()); err == nil {
		t.Fatal("want scan error for TEXT updated_at")
	}
}

// Given refs without a slash, with a scheme and double slash, and with a
// single slash, When redactRef runs, Then each shape truncates (or passes
// through) as designed.
func TestRedactRefShapes(t *testing.T) {
	if got := redactRef("nocolon"); got != "nocolon" {
		t.Fatalf("no-slash ref = %q", got)
	}
	// The helper truncates at the second slash's offset (kept verbatim:
	// scheme, colon, and the slash pair collapse to the prefix up to it).
	if got := redactRef("sch://host/db"); got != "sch:/" {
		t.Fatalf("full ref = %q", got)
	}
	if got := redactRef("a/b"); got != "a/b" {
		t.Fatalf("single-slash ref = %q", got)
	}
}

// skipIfRootOrWindows guards permission-based tests: root ignores file modes
// and Windows ACLs behave differently.
func skipIfRootOrWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("read-only directory semantics differ on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root ignores directory permissions")
	}
}

// Given a key path under a read-only directory (the MkdirAll failure
// branch), When LoadOrCreateCrypto runs, Then it fails with a
// "create key dir" error.
func TestLoadOrCreateCryptoDirFailure(t *testing.T) {
	skipIfRootOrWindows(t)
	dir := t.TempDir()
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreateCrypto(filepath.Join(ro, "sub", "secret.key"))
	if err == nil {
		t.Fatal("want create-key-dir failure under read-only parent")
	}
	if !strings.Contains(err.Error(), "create key dir") {
		t.Fatalf("want create key dir error, got %v", err)
	}
}

// Given an existing but read-only key directory (the temp-key write
// failure branch: ReadFile misses with ENOENT while MkdirAll succeeds and
// WriteFile fails), When LoadOrCreateCrypto runs, Then it fails with a
// key creation error.
func TestLoadOrCreateCryptoWriteFailure(t *testing.T) {
	skipIfRootOrWindows(t)
	dir := t.TempDir()
	ro := filepath.Join(dir, "ro2")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreateCrypto(filepath.Join(ro, "secret.key"))
	if err == nil {
		t.Fatal("want write-key failure in read-only dir")
	}
	if !strings.Contains(err.Error(), "key") {
		t.Fatalf("want key creation error, got %v", err)
	}
}
