package store

import (
	"github.com/projanvil/woca/engine/settings"

	"path/filepath"
	"testing"

	"github.com/projanvil/woca/internal/wocadb"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := wocadb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Store{db: db}
}

// Given the debug-log setting, When it defaults, applies, saves, and
// loads, Then it starts off, "on" enables and persists, an explicit
// "false" also persists (empty-means-skip must not apply to bools),
// "maybe" is rejected, and KeyValue renders the stored value.
func TestDebugLogSettingRoundTrip(t *testing.T) {
	st := newTestStore(t)

	cfg := st.Load()
	if cfg.DebugLog {
		t.Fatal("debug-log must default to off")
	}
	if err := settings.Apply(&cfg, settings.KeyDebugLog, "on"); err != nil {
		t.Fatal(err)
	}
	if !cfg.DebugLog {
		t.Fatal("settings.Apply(on) did not enable")
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}

	// Reload: the row survives (including an explicit later disable).
	if re := st.Load(); !re.DebugLog {
		t.Fatal("debug-log did not persist")
	}
	cfg = st.Load()
	if err := settings.Apply(&cfg, settings.KeyDebugLog, "false"); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if re := st.Load(); re.DebugLog {
		t.Fatal("explicit disable did not persist (empty-means-skip must not apply to bools)")
	}

	if err := settings.Apply(&settings.Settings{}, settings.KeyDebugLog, "maybe"); err == nil {
		t.Fatal("invalid bool should be rejected")
	}
	if v := settings.KeyValue(st.Load(), settings.KeyDebugLog); v != "false" {
		t.Fatalf("KeyValue = %q", v)
	}
}
