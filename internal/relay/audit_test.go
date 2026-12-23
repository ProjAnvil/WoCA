package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Given a regular file where the audit log's parent directory would sit,
// When NewAuditLog opens a log beneath it, Then the open fails.
func TestNewAuditLogBadPath(t *testing.T) {
	// The audit target's parent is a regular file: open must fail.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAuditLog(filepath.Join(blocker, "audit.log")); err == nil {
		t.Fatal("audit log inside a file must fail")
	}
}

// Given an empty audit path (discard mode), When an event is recorded and
// the log closed, Then the entry is dropped and Close returns nil.
func TestAuditLogDiscardClose(t *testing.T) {
	// The empty path discards entries and closes nil-safe.
	a, err := NewAuditLog("")
	if err != nil {
		t.Fatal(err)
	}
	a.Event(AuditBridgeUp, "home-mac", "")
	if err := a.Close(); err != nil {
		t.Fatalf("discard close: %v", err)
	}
}

// Given an audit log on disk, When a revocation event is recorded and the
// log closed, Then the JSON line carries event, key, detail, and ts, and
// the file is created with 0600 permissions.
func TestAuditLogEventFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	a, err := NewAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	a.Event(AuditRevocation, "home-mac", "key revoked")
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := string(data)
	for _, want := range []string{`"event":"revocation"`, `"key":"home-mac"`, `"detail":"key revoked"`, `"ts":"`} {
		if !strings.Contains(line, want) {
			t.Fatalf("audit line %s missing %s", line, want)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("audit log mode %v, want 0600", info.Mode().Perm())
	}
}
