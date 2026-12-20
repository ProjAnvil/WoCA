package ladym_test

import (
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/memory/ladym"
)

// TestEngineBuildsFromConfig pins the embedded construction: a temp database,
// hashing embedding (no network, no keys) — and the returned engine
// satisfies engine.MemoryEngine, the host-facing alias.
func TestEngineBuildsFromConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WOCA_LADYM_EMBED_KEY", "") // hashing backend: no key path

	var eng engine.MemoryEngine
	e, err := ladym.Engine(ladym.EngineConfig{
		DBPath:           filepath.Join(t.TempDir(), "mem.db"),
		DefaultWorkspace: "ws",
		Embedding:        "hashing",
		LLM:              "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	eng = e
	if eng.Description() == "" {
		t.Fatal("empty description")
	}

	// The remember/recall round trip works against the embedded store.
	id, err := eng.Remember(t.Context(), "ws", "partner engine fact", nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Fatal("remember returned no id")
	}
	hits, err := eng.Recall(t.Context(), "partner fact", "ws", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("recall found nothing")
	}
}

// TestRemoteBuildsClient pins the remote construction: the client is lazy
// (no connection at build time); the description names the remote engine.
func TestRemoteBuildsClient(t *testing.T) {
	e, err := ladym.Remote(ladym.RemoteConfig{Endpoint: "http://ladym.invalid:8080"})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.Description() == "" {
		t.Fatal("empty description")
	}
}
