package nacosrt

// Pack v2 codec tests: sandbox backends ride the pack, v1 packs decode as
// an empty sandbox set (backward-compatible read), future versions are
// refused loudly.

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/wocadb"
)

func openPackDB(t *testing.T) *wocadb.DB {
	t.Helper()
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "pack.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func createSandboxTable(t *testing.T, db *wocadb.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS sandbox_backends (
		id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE,
		type TEXT NOT NULL DEFAULT 'contract-http',
		endpoint TEXT NOT NULL, timeout_ms INTEGER NOT NULL DEFAULT 120000,
		enabled INTEGER NOT NULL DEFAULT 0,
		last_probe_at INTEGER, last_probe_ok INTEGER, last_probe_error TEXT,
		options TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

// createV1Tables provisions the pre-sandbox table set ExportPack reads.
func createV1Tables(t *testing.T, db *wocadb.DB) {
	t.Helper()
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS managed_skills (
			name TEXT PRIMARY KEY, description TEXT NOT NULL DEFAULT '', body TEXT NOT NULL, updated_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS managed_mcp (
			name TEXT PRIMARY KEY, spec TEXT NOT NULL, updated_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS gw_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
}

// Given a database with one sandbox backend row, When the pack is
// exported and a sandbox API key is stored, Then the row round-trips
// with its probe fields, the key rides Secrets under the sandbox
// namespace (never the row), and the encoded pack decodes back with
// the sandbox intact.
func TestPackV3RoundTripWithSandboxes(t *testing.T) {
	db := openPackDB(t)
	createV1Tables(t, db)
	createSandboxTable(t, db)
	if _, err := db.Exec(`INSERT INTO sandbox_backends
		(id, name, type, endpoint, timeout_ms, enabled, last_probe_at, last_probe_ok, last_probe_error, created_at, updated_at)
		VALUES ('sb-1', 'fake', 'contract-http', 'http://127.0.0.1:9999', 120000, 1, 1700000000000, 1, '', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	st := openTestStore(t)

	pack, err := ExportPack(context.Background(), st, db)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if pack.Version != 3 {
		t.Fatalf("pack version = %d want 3", pack.Version)
	}
	if len(pack.Sandboxes) != 1 {
		t.Fatalf("sandboxes = %+v", pack.Sandboxes)
	}
	row := pack.Sandboxes[0]
	if row.ID != "sb-1" || row.Name != "fake" || row.Type != "contract-http" ||
		row.Endpoint != "http://127.0.0.1:9999" || !row.Enabled || !row.LastProbeOK || row.LastProbeAt != 1700000000000 {
		t.Fatalf("row = %+v", row)
	}

	// The key rides Secrets under the sandbox namespace, not the row.
	st.SetSecret("sandbox-api-key:sb-1", "k")
	pack, err = ExportPack(context.Background(), st, db)
	if err != nil {
		t.Fatal(err)
	}
	if pack.Secrets["sandbox-api-key:sb-1"] != "k" {
		t.Fatalf("secret missing from pack: %+v", pack.Secrets)
	}
	// The row itself never carries the key.
	rawRow, _ := json.Marshal(pack.Sandboxes[0])
	if bytes.Contains(rawRow, []byte(`"k"`)) {
		t.Fatalf("row leaks the key: %s", rawRow)
	}

	raw, err := pack.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePack(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(decoded.Sandboxes) != 1 || decoded.Sandboxes[0].ID != "sb-1" {
		t.Fatalf("decoded sandboxes = %+v", decoded.Sandboxes)
	}
}

// TestPackV1BackwardCompatible: v1 packs predate sandbox backends.
// Fresh deployments only: v1 packs (pre-sandbox) are refused outright.
// Given a v1 pack, When it is decoded, Then it is refused.
func TestPackV1Refused(t *testing.T) {
	if _, err := DecodePack(`{"version":1,"generation":"g","settings":{"model":"m"}}`); err == nil {
		t.Fatal("v1 pack must be refused")
	}
}

// TestPackV4Refused: a future pack must not half-apply. Given a v4
// pack, When it is decoded, Then it is refused.
func TestPackV4Refused(t *testing.T) {
	if _, err := DecodePack(`{"version":4,"generation":"","settings":{}}`); err == nil {
		t.Fatal("v4 pack must be refused")
	}
}

// Given a config store with the operator's apps-enabled=false row written,
// When the pack is exported and applied to a role's settings store,
// Then the pinned false survives the round trip — the role's effective
// settings carry a managed off, not the struct's indistinguishable zero.
func TestPackPinsManagedAppsOff(t *testing.T) {
	db := openPackDB(t)
	createV1Tables(t, db)
	createSandboxTable(t, db)
	st := openTestStore(t)
	cfg := st.Load()
	cfg.AppsEnabled = false
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if !st.HasKey("apps_enabled") {
		t.Fatal("save did not write the apps_enabled row")
	}

	pack, err := ExportPack(context.Background(), st, db)
	if err != nil {
		t.Fatal(err)
	}
	if pack.PinnedBools["apps-enabled"] {
		t.Fatalf("pinned = %v, want a managed false", pack.PinnedBools)
	}

	role := openTestStore(t)
	role.SetManagedPinned(pack.Settings, pack.PinnedBools)
	if role.Load().AppsEnabled {
		t.Fatal("role effective settings kept apps enabled despite the pinned false")
	}
}

// Given a config store with apps-enabled pinned ON (a row the operator
// wrote), When the pack round-trips to a role, Then the managed true
// applies and locks the switch against a local disable — the pin channel
// carries both values, the whole point of pack v3.
func TestPackPinsManagedAppsOn(t *testing.T) {
	db := openPackDB(t)
	createV1Tables(t, db)
	createSandboxTable(t, db)
	st := openTestStore(t)
	if err := st.Save(settings.Default()); err != nil {
		t.Fatal(err)
	}
	if !st.HasKey("apps_enabled") {
		t.Fatal("save did not write the apps_enabled row")
	}

	pack, err := ExportPack(context.Background(), st, db)
	if err != nil {
		t.Fatal(err)
	}
	if !pack.PinnedBools["apps-enabled"] {
		t.Fatalf("pinned = %v, want a managed true", pack.PinnedBools)
	}

	role := openTestStore(t)
	role.SetManagedPinned(pack.Settings, pack.PinnedBools)
	if !role.Load().AppsEnabled {
		t.Fatal("managed true did not survive the round trip")
	}
	cfg := role.Load()
	cfg.AppsEnabled = false
	if err := role.Save(cfg); err == nil || !strings.Contains(err.Error(), "apps-enabled") {
		t.Fatalf("local disable of a pinned-on capability saved: %v", err)
	}
}

// The sandbox table is part of the v2 schema: a database without it
// is a broken deployment, and ExportPack must say so instead of
// silently exporting an empty sandbox set. Given only the pre-sandbox
// tables, When ExportPack runs, Then it errors.
func TestExportMissingSandboxTableErrors(t *testing.T) {
	db := openPackDB(t)
	// Only the pre-sandbox table set — sandbox_backends missing.
	createV1Tables(t, db)
	st := openTestStore(t)
	if _, err := ExportPack(context.Background(), st, db); err == nil {
		t.Fatal("export without sandbox table must fail")
	}
}
