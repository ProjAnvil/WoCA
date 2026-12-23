package tenantcmd

// Gap tests: the CLI's error branches — database open failures, broken
// tables, unknown tenants, and revoke/keys failure surfacing.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/internal/wocadb"
)

// brokenDB migrates a valid database then marks it read-only so store
// writes fail while opens keep succeeding.
func brokenDB(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "broken.db")
	path := "sqlite:" + file
	db, err := wocadb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCmd(t *testing.T, db string, args ...string) error {
	t.Helper()
	cmd := New()
	cmd.SetArgs(append([]string{"--db", db}, args...))
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

// Given an unopenable database path and db=none, When the list
// command runs against each, Then both fail.
func TestTenantCmdOpenFailures(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, "sqlite:"+filepath.Join(blocker, "x.db"), "list"); err == nil {
		t.Fatal("unopenable database should fail the command")
	}
	if err := runCmd(t, "none", "list"); err == nil {
		t.Fatal("db=none should be rejected for tenant management")
	}
}

// Given a read-only database, When create, list, issue, and keys run
// against it, Then each command fails.
func TestTenantCmdStoreFailures(t *testing.T) {
	db := brokenDB(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"create", []string{"create", "acme"}},
		{"list", []string{"list"}},
		{"issue", []string{"issue", "--user", "u_x", "t_missing"}},
		{"keys", []string{"keys", "t_missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := runCmd(t, db, tc.args...); err == nil {
				t.Fatalf("%v should fail on a broken store", tc.args)
			}
		})
	}
}

// Given a created tenant, When a key is issued, listed, and revoked
// (twice), Then the key lands in the store, the revoke succeeds, and
// the second revoke is an idempotent no-op or a loud failure — never
// a crash.
func TestTenantCmdRevokeLifecycle(t *testing.T) {
	path := "sqlite:" + filepath.Join(t.TempDir(), "ok.db")

	if err := runCmd(t, path, "create", "acme"); err != nil {
		t.Fatal(err)
	}
	st, closeDB, err := OpenTenantStore(path)
	if err != nil {
		t.Fatal(err)
	}
	tenants, err := st.ListTenants(t.Context())
	if err != nil {
		closeDB()
		t.Fatal(err)
	}
	tid := ""
	for _, tn := range tenants {
		if tn.Name == "acme" {
			tid = tn.ID
		}
	}
	if tid == "" {
		closeDB()
		t.Fatalf("created tenant missing: %v", tenants)
	}
	if err := runCmd(t, path, "issue", "--name", "primary", tid); err != nil {
		closeDB()
		t.Fatal(err)
	}
	keys, _, err := st.ListKeys(t.Context(), tid, "", "", "", 200, 0)
	if err != nil || len(keys) != 1 {
		closeDB()
		t.Fatalf("keys = %v %v", keys, err)
	}
	if err := runCmd(t, path, "revoke", keys[0].Prefix); err != nil {
		closeDB()
		t.Fatal(err)
	}
	// Revoking again is an idempotent no-op (or a loud failure — both
	// keep the CLI honest; only a crash would be wrong).
	_ = runCmd(t, path, "revoke", keys[0].Prefix)
	closeDB()
}
