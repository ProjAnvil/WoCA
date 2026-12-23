package ladym_test

import (
	"path/filepath"
	"testing"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/memory/ladym"
)

// TestEngineBuildsFromConfig pins the embedded construction.
//
// Given a temp HOME and a config pointing at a temp database with hashing
// embedding (no network, no keys), When ladym.Engine builds the engine,
// Then the result satisfies the engine.MemoryEngine host-facing alias,
// exposes a non-empty description, and a Remember/Recall round trip works
// against the embedded store.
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

// TestRemoteBuildsClient pins the remote construction.
//
// Given a remote config for an endpoint with no live server, When
// ladym.Remote builds the client, Then construction succeeds lazily (no
// connection is made at build time) and the description is non-empty.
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
