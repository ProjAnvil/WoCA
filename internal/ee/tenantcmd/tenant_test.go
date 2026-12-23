package tenantcmd

import (
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func exec(t *testing.T, args ...string) error {
	t.Helper()
	cmd := New()
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

func dbPath(t *testing.T) string {
	return "sqlite:" + filepath.Join(t.TempDir(), "t.db")
}

// Given the CLI over a fresh database, When create, list, issue,
// keys, and revoke of an unknown prefix run, Then each succeeds,
// the created tenant is listed in the store, and revoking an unknown
// prefix is not an error.
func TestTenantCmdLifecycle(t *testing.T) {
	db := dbPath(t)
	if err := exec(t, "--db", db, "create", "Acme"); err != nil {
		t.Fatal(err)
	}
	if err := exec(t, "--db", db, "list"); err != nil {
		t.Fatal(err)
	}
	st, closeDB, err := OpenTenantStore(db)
	if err != nil {
		t.Fatal(err)
	}
	tenants, _ := st.ListTenants(t.Context())
	closeDB()
	if len(tenants) == 0 {
		t.Fatal("no tenants after create")
	}
	tid := tenants[0].ID
	if err := exec(t, "--db", db, "issue", tid, "--name", "ci-key"); err != nil {
		t.Fatal(err)
	}
	if err := exec(t, "--db", db, "keys", tid); err != nil {
		t.Fatal(err)
	}
	if err := exec(t, "--db", db, "revoke", "nonexistent"); err != nil {
		t.Fatal(err) // revoking unknown is not an error, but exec succeeds
	}
}

// Given --db none, When the list command runs, Then it fails.
func TestTenantCmdRequiresDB(t *testing.T) {
	if err := exec(t, "--db", "none", "list"); err == nil {
		t.Fatal("tenant without a database succeeded")
	}
}

// Given an issue aimed at an unknown tenant id, When the command
// runs, Then it fails.
func TestTenantIssueUnknown(t *testing.T) {
	db := dbPath(t)
	if err := exec(t, "--db", db, "create", "X"); err != nil {
		t.Fatal(err)
	}
	if err := exec(t, "--db", db, "issue", "t_missing"); err == nil {
		t.Fatal("issue for unknown tenant succeeded")
	}
}

var _ = cobra.Command{}
