// Package ladym is the official LadyM partner for the woca engine: the
// LadyM factual-memory engines behind the engine's memory interface
// (engine.MemoryEngine) — the embedded engine (its own database inside the
// host process) and the remote client (a LadyM service data-plane).
//
// Importing this package links LadyM and, with it, prometheus (~+24 MB
// binary) — the partner rule: the engine core ships an in-memory default
// and stays dependency-free; a host pays for LadyM only when it asks.
//
//	eng, _ := engine.New(ctx, ...,
//		engine.WithMemoryEngine(ladym.Engine(ladym.EngineConfig{
//			DBPath: "/var/lib/myapp/memories.db",
//		})),
//	)
package ladym

import (
	"github.com/projanvil/langchain-golang/core/language"

	"github.com/projanvil/woca/internal/memory"
	intladym "github.com/projanvil/woca/internal/memory/ladym"
)

// EngineConfig carries everything the embedded LadyM engine needs. Zero
// values keep LadyM's own defaults (a database under the woca home, the
// hashing embedding, no LLM consolidation).
type EngineConfig struct {
	// DBPath is the engine's database (absolute; "~" expanded). Empty
	// resolves to the default under the woca home.
	DBPath string
	// DefaultWorkspace scopes memories when a run carries none.
	DefaultWorkspace string
	// Embedding selects the vector backend: inherit | hashing | openai |
	// ollama | http (LadyM's own vocabulary).
	Embedding        string
	EmbeddingModel   string
	EmbeddingBaseURL string
	EmbeddingAPIKey  string
	// LLM selects offline consolidation: inherit | none. With inherit the
	// ChatModel below is reused for System 2 cycles.
	LLM       string
	ChatModel language.ChatModel
	// OpenAI credentials for the openai embedding backend.
	OpenAIKey     string
	OpenAIBaseURL string
	// DictDir overrides the CJK dictionary directory (Han/Kana
	// segmentation); empty resolves to the default under the woca home.
	DictDir string
}

// Engine builds the embedded LadyM engine: its database lives inside this
// process. Single-process hosts get the full memory subsystem (semantic
// recall, attention-gated facts, episodic events, System 2 consolidation,
// code indexing) with no external service.
func Engine(cfg EngineConfig) (memory.Engine, error) {
	return intladym.Build(intladym.BuildInput{
		EngineEnabled:    true,
		DBPath:           intladym.ExpandHome(cfg.DBPath),
		DefaultWorkspace: cfg.DefaultWorkspace,
		Embedding:        cfg.Embedding,
		EmbeddingModel:   cfg.EmbeddingModel,
		EmbeddingBaseURL: cfg.EmbeddingBaseURL,
		EmbeddingAPIKey:  cfg.EmbeddingAPIKey,
		LLM:              cfg.LLM,
		ChatModel:        cfg.ChatModel,
		OpenAIKey:        cfg.OpenAIKey,
		OpenAIBaseURL:    cfg.OpenAIBaseURL,
		DictDir:          cfg.DictDir,
	})
}

// RemoteConfig points at a LadyM service data-plane.
type RemoteConfig struct {
	Endpoint string
	Username string
	Password string
}

// Remote builds the LadyM remote client: the memory subsystem served by a
// LadyM deployment (the multi-tenant posture — memory state shared across
// processes, nothing embedded locally).
func Remote(cfg RemoteConfig) (memory.Engine, error) {
	return intladym.BuildRemote(intladym.RemoteConfig{
		Endpoint: cfg.Endpoint,
		Username: cfg.Username,
		Password: cfg.Password,
	})
}
