package store

import (
	"testing"

	"github.com/projanvil/woca/engine/settings"
)

// Given settings.Default().Normalize, When the LadyM fields are
// inspected, Then the engine defaults to ladym with inherit embedding/LLM,
// autoretain on, top-k 6, and system2 interval 300.
func TestLadyMDefaults(t *testing.T) {
	got, err := settings.Default().Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.MemoryEngine != settings.MemoryEngineLadyM {
		t.Fatalf("memory engine default = %q, want ladym", got.MemoryEngine)
	}
	if got.LadyMEmbedding != settings.LadyMEmbeddingInherit {
		t.Fatalf("embedding default = %q, want inherit", got.LadyMEmbedding)
	}
	if got.LadyMLLM != settings.LadyMLLMInherit {
		t.Fatalf("llm default = %q, want inherit", got.LadyMLLM)
	}
	if !got.LadyMAutoRetain {
		t.Fatal("autoretain default should be true")
	}
	if got.LadyMTopK != 6 {
		t.Fatalf("topk default = %d, want 6", got.LadyMTopK)
	}
	if got.LadyMSystem2Interval != 300 {
		t.Fatalf("system2 interval default = %d, want 300", got.LadyMSystem2Interval)
	}
}

// Given the LadyM keys, When settings.Apply parses values, Then engine
// enum values, top-k 1-20, interval >= 60, and bools/paths are accepted
// while unknown enums, out-of-range numbers, and the embedding API key (a
// secret) are rejected.
func TestApplyLadyMKeys(t *testing.T) {
	cfg := settings.Default()
	cases := []struct {
		key, value string
		wantErr    bool
	}{
		{settings.KeyMemoryEngine, "none", false},
		{settings.KeyMemoryEngine, "ladym", false},
		{settings.KeyMemoryEngine, "bogus", true},
		{settings.KeyLadyMEmbedding, "hashing", false},
		{settings.KeyLadyMEmbedding, "inherit", false},
		{settings.KeyLadyMEmbedding, "nope", true},
		{settings.KeyLadyMLLM, "none", false},
		{settings.KeyLadyMLLM, "inherit", false},
		{settings.KeyLadyMLLM, "weird", true},
		{settings.KeyLadyMTopK, "20", false},
		{settings.KeyLadyMTopK, "21", true},
		{settings.KeyLadyMTopK, "0", true},
		{settings.KeyLadyMSystem2Interval, "60", false},
		{settings.KeyLadyMSystem2Interval, "59", true},
		{settings.KeyLadyMAutoRetain, "false", false},
		{settings.KeyLadyMDBPath, "/tmp/x.db", false},
		{settings.KeyLadyMEmbeddingModel, "text-embedding-3-small", false},
		{settings.KeyLadyMEmbeddingBaseURL, "https://x", false},
		{settings.KeyLadyMEmbeddingAPIKey, "sk-x", true}, // secret: settings.Apply must refuse
	}
	for _, c := range cases {
		err := settings.Apply(&cfg, c.key, c.value)
		if c.wantErr && err == nil {
			t.Fatalf("Apply(%s=%s) should fail", c.key, c.value)
		}
		if !c.wantErr && err != nil {
			t.Fatalf("Apply(%s=%s): %v", c.key, c.value, err)
		}
	}
}

// Given snake_case key/value pairs, When applyPairs writes them into a
// Settings, Then the engine, db path, top-k, system2 flag, and interval
// land on the struct.
func TestLadyMPairsRoundTrip(t *testing.T) {
	base := settings.Default()
	pairs := map[string]string{
		"memory_engine":            "none",
		"ladym_db_path":            "/tmp/mem.db",
		"ladym_embedding":          "hashing",
		"ladym_embedding_model":    "m1",
		"ladym_embedding_base_url": "https://e",
		"ladym_llm":                "none",
		"ladym_topk":               "12",
		"ladym_system2":            "true",
		"ladym_system2_interval":   "600",
	}
	applyPairs(&base, pairs)
	if base.MemoryEngine != "none" || base.LadyMDBPath != "/tmp/mem.db" || base.LadyMTopK != 12 ||
		!base.LadyMSystem2 || base.LadyMSystem2Interval != 600 {
		t.Fatalf("applyPairs mismatch: %+v", base)
	}
}

// Given a fully configured LadyM settings struct saved to the store, When
// Load runs, Then every field (engine, db path, embedding trio, LLM,
// autoretain=false, top-k, system2 flag and interval) comes back
// unchanged.
func TestLadyMSaveRoundTrip(t *testing.T) {
	st := openTest(t)
	cfg := settings.Settings{
		MemoryEngine:          settings.MemoryEngineNone,
		LadyMDBPath:           "/tmp/ladym.db",
		LadyMEmbedding:        settings.LadyMEmbeddingHashing,
		LadyMEmbeddingModel:   "text-embedding-3-small",
		LadyMEmbeddingBaseURL: "https://embed.example",
		LadyMLLM:              settings.LadyMLLMNone,
		LadyMAutoRetain:       false,
		LadyMTopK:             15,
		LadyMSystem2:          true,
		LadyMSystem2Interval:  900,
	}
	if err := st.Save(cfg); err != nil {
		t.Fatal(err)
	}
	got := st.Load()
	if got.MemoryEngine != settings.MemoryEngineNone || got.LadyMDBPath != "/tmp/ladym.db" ||
		got.LadyMEmbedding != settings.LadyMEmbeddingHashing || got.LadyMEmbeddingModel != "text-embedding-3-small" ||
		got.LadyMEmbeddingBaseURL != "https://embed.example" || got.LadyMLLM != settings.LadyMLLMNone {
		t.Fatalf("save round trip mismatch: %+v", got)
	}
	if got.LadyMTopK != 15 || got.LadyMSystem2Interval != 900 || !got.LadyMSystem2 {
		t.Fatalf("save round trip mismatch (nums/bool): %+v", got)
	}
	if got.LadyMAutoRetain {
		t.Fatal("ladym_autoretain=false must survive Save/Load")
	}
}
