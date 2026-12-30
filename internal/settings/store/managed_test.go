package store

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/settings"
)

// Given a user-saved model and a managed overlay setting provider and
// model, When Load runs, Then managed values win; when Save tries to
// change a locked field, Then it is rejected with a "locked" error while
// untouched fields stay writable, and clearing the overlay restores write
// access.
func TestManagedOverridesAndLocks(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// User preference first.
	if err := st.Save(settings.Settings{Model: "user-model"}); err != nil {
		t.Fatal(err)
	}
	st.SetManaged(settings.Settings{Provider: "openai", Model: "managed-model"})

	// Reads: managed wins.
	got := st.Load()
	if got.Model != "managed-model" || got.Provider != "openai" {
		t.Fatalf("load = %+v", got)
	}

	// Writes to locked fields are rejected…
	if err := st.Save(settings.Settings{Model: "user-model-2"}); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("model write should be locked, got %v", err)
	}
	if err := st.Save(settings.Settings{Provider: "anthropic"}); err == nil {
		t.Fatal("provider write should be locked")
	}
	// …but untouched fields stay writable.
	if err := st.Save(settings.Settings{CheckpointDir: "/tmp/cks"}); err != nil {
		t.Fatalf("unmanaged field write: %v", err)
	}

	// Clearing the overlay restores write access.
	st.SetManaged(settings.Settings{})
	if err := st.Save(settings.Settings{Model: "user-model-3"}); err != nil {
		t.Fatalf("write after clearing overlay: %v", err)
	}
}

// Given user-saved memory settings and a managed overlay pinning the
// memory engine, top-k, and embedding, When Load runs, Then managed
// values win; writes to locked memory keys are rejected with a "locked"
// error while other fields (e.g. model) stay writable.
func TestManagedMemoryOverlay(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// User preference first.
	if err := st.Save(settings.Settings{Model: "user-model", LadyMTopK: 3}); err != nil {
		t.Fatal(err)
	}
	st.SetManaged(settings.Settings{
		MemoryEngine:   settings.MemoryEngineNone,
		LadyMTopK:      12,
		LadyMEmbedding: settings.LadyMEmbeddingHashing,
	})

	// Reads: managed wins.
	got := st.Load()
	if got.MemoryEngine != settings.MemoryEngineNone || got.LadyMTopK != 12 || got.LadyMEmbedding != settings.LadyMEmbeddingHashing {
		t.Fatalf("load = %+v", got)
	}

	// Writes to locked memory keys are rejected…
	if err := st.Save(settings.Settings{MemoryEngine: settings.MemoryEngineLadyM}); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("memory_engine write should be locked, got %v", err)
	}
	if err := st.Save(settings.Settings{LadyMTopK: 8}); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("ladym_topk write should be locked, got %v", err)
	}
	// …but unlocked fields stay writable.
	if err := st.Save(settings.Settings{Model: "user-model-2"}); err != nil {
		t.Fatalf("unmanaged field write: %v", err)
	}
}

// Given a managed.json file, When LoadManaged parses it, Then provider
// and max_tokens decode; invalid JSON and a missing file each fail.
func TestLoadManagedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "managed.json")
	os.WriteFile(path, []byte(`{"provider":"openai","max_tokens":4096}`), 0o644)
	m, err := settings.LoadManaged(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.Provider != "openai" || m.MaxTokens != 4096 {
		t.Fatalf("managed = %+v", m)
	}

	os.WriteFile(path, []byte("{not json"), 0o644)
	if _, err := settings.LoadManaged(path); err == nil {
		t.Fatal("invalid JSON should fail")
	}
	if _, err := settings.LoadManaged(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing file should fail")
	}
}

// Given a managed overlay covering every field, When Load runs, Then each
// overlay value (scalars, backends, output style, memory engine, LadyM
// embedding/LLM group) wins; when a Save changes any managed field, Then
// it is rejected; re-saving the managed values verbatim is allowed, and
// clearing the overlay restores the persisted database values.
func TestManagedOverlayAllFieldsAndLocks(t *testing.T) {
	st := newCryptoStore(t)
	base := settings.Settings{
		Provider: "openai", Model: "m1", MaxTokens: 111, Temperature: 0.4,
		AnthropicBaseURL: "http://a", OpenAIBaseURL: "http://o",
		CheckpointBackend: settings.CheckpointPostgres, CheckpointDir: "/ck",
		OutputStyle: "concise", MemoryEngine: settings.MemoryEngineNone, LadyMDBPath: "/lady.db",
		LadyMEmbedding: settings.LadyMEmbeddingOpenAI, LadyMEmbeddingModel: "emb-1", LadyMEmbeddingBaseURL: "http://emb",
		LadyMLLM: settings.LadyMLLMNone, LadyMTopK: 9, LadyMSystem2Interval: 90,
	}
	st.SetManaged(base)
	got := st.Load()
	if got.Provider != "openai" || got.Model != "m1" || got.MaxTokens != 111 || got.Temperature != 0.4 {
		t.Fatalf("overlay scalars = %+v", got)
	}
	if got.CheckpointBackend != settings.CheckpointPostgres || got.CheckpointDir != "/ck" {
		t.Fatalf("overlay backends = %+v", got)
	}
	if got.OutputStyle != "concise" || got.MemoryEngine != settings.MemoryEngineNone || got.LadyMDBPath != "/lady.db" {
		t.Fatalf("overlay misc = %+v", got)
	}
	if got.LadyMEmbedding != settings.LadyMEmbeddingOpenAI || got.LadyMEmbeddingModel != "emb-1" || got.LadyMEmbeddingBaseURL != "http://emb" {
		t.Fatalf("overlay embedding = %+v", got)
	}
	if got.LadyMLLM != settings.LadyMLLMNone || got.LadyMTopK != 9 || got.LadyMSystem2Interval != 90 {
		t.Fatalf("overlay ladym = %+v", got)
	}

	// Writes that would change any managed field are rejected.
	changed := got
	changed.Provider = "glm"
	if err := st.Save(changed); err == nil {
		t.Fatal("provider should be locked")
	}
	changed = got
	changed.Model = "other"
	if err := st.Save(changed); err == nil {
		t.Fatal("model should be locked")
	}
	changed = got
	changed.MaxTokens = 222
	if err := st.Save(changed); err == nil {
		t.Fatal("max-tokens should be locked")
	}
	changed = got
	changed.Temperature = 1
	if err := st.Save(changed); err == nil {
		t.Fatal("temperature should be locked")
	}
	for _, mut := range []func(*settings.Settings){
		func(s *settings.Settings) { s.AnthropicBaseURL = "x" },
		func(s *settings.Settings) { s.OpenAIBaseURL = "x" },
		func(s *settings.Settings) { s.CheckpointBackend = settings.CheckpointFile },
		func(s *settings.Settings) { s.CheckpointDir = "x" },
		func(s *settings.Settings) { s.OutputStyle = "x" },
		func(s *settings.Settings) { s.MemoryEngine = settings.MemoryEngineLadyM },
		func(s *settings.Settings) { s.LadyMDBPath = "x" },
		func(s *settings.Settings) { s.LadyMEmbedding = settings.LadyMEmbeddingHashing },
		func(s *settings.Settings) { s.LadyMEmbeddingModel = "x" },
		func(s *settings.Settings) { s.LadyMEmbeddingBaseURL = "x" },
		func(s *settings.Settings) { s.LadyMLLM = settings.LadyMLLMInherit },
		func(s *settings.Settings) { s.LadyMTopK = 5 },
		func(s *settings.Settings) { s.LadyMSystem2Interval = 100 },
	} {
		changed := got
		mut(&changed)
		if err := st.Save(changed); err == nil {
			t.Errorf("field should be locked after mutation %+v", changed)
		}
	}
	// Saving the managed values themselves is fine, and clearing the overlay
	// restores the database values.
	if err := st.Save(got); err != nil {
		t.Fatalf("saving managed values = %v", err)
	}
	st.SetManaged(settings.Settings{}) // empty overlay clears it
	// The managed values were persisted above, so they now come from the DB.
	if got := st.Load(); got.Model != "m1" || got.Provider != "openai" {
		t.Fatalf("after clear = %+v", got)
	}
}

// Given an apps-enabled pin in either direction (the config plane can turn
// the capability off AND on — the pin channel exists because the overlay
// struct cannot express a managed false), When Load resolves and Save
// attempts local flips, Then both pinned values apply and both directions
// are locked; the max-bytes overlay locks the same way and an un-pinned
// store keeps local control.
func TestManagedPinnedAppsBothDirections(t *testing.T) {
	t.Run("pinned false locks on", func(t *testing.T) {
		st := newCryptoStore(t)
		st.SetManagedPinned(settings.Settings{AppsEnabled: false}, map[string]bool{settings.KeyAppsEnabled: false})
		if st.Load().AppsEnabled {
			t.Fatal("pinned false did not apply")
		}
		// Flipping it on locally is refused — the pin locks both ways.
		cfg := st.Load()
		cfg.AppsEnabled = true
		if err := st.Save(cfg); err == nil || !strings.Contains(err.Error(), "apps-enabled") {
			t.Fatalf("local enable of a pinned-off capability saved: %v", err)
		}
	})

	t.Run("pinned true locks off", func(t *testing.T) {
		st := newCryptoStore(t)
		st.SetManagedPinned(settings.Settings{AppsEnabled: true}, map[string]bool{settings.KeyAppsEnabled: true})
		if !st.Load().AppsEnabled {
			t.Fatal("pinned true did not apply")
		}
		cfg := st.Load()
		cfg.AppsEnabled = false
		if err := st.Save(cfg); err == nil || !strings.Contains(err.Error(), "apps-enabled") {
			t.Fatalf("local disable of a pinned-on capability saved: %v", err)
		}
		// The locked surface reports the pin so settings UIs render it
		// read-only with its source.
		if !slices.Contains(st.ManagedFields(), settings.KeyAppsEnabled) {
			t.Fatalf("managed fields = %v", st.ManagedFields())
		}
	})

	t.Run("max-bytes overlays and locks, zero leaves the field", func(t *testing.T) {
		st := newCryptoStore(t)
		st.SetManagedPinned(settings.Settings{AppsMaxBytes: 524288}, nil)
		if got := st.Load().AppsMaxBytes; got != 524288 {
			t.Fatalf("max-bytes overlay = %d", got)
		}
		cfg := st.Load()
		cfg.AppsMaxBytes = 131072
		if err := st.Save(cfg); err == nil || !strings.Contains(err.Error(), "apps-max-bytes") {
			t.Fatalf("local cap change under a managed cap saved: %v", err)
		}
		// An overlay without the pin leaves the field local.
		st.SetManagedPinned(settings.Settings{}, nil)
		cfg = st.Load()
		if err := st.Save(cfg); err != nil {
			t.Fatalf("unpinned save refused: %v", err)
		}
	})
}
