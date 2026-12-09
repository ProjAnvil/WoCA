// Package sqlite is the official sqlite partner for the woca engine: the
// durable checkpoint saver (one checkpoints.db inside a directory), built on
// the langgraph checkpoint sqlite companion module with woca's typed serde.
//
// Importing this package links modernc.org/sqlite (~+6 MB binary) — that is
// the point of the partner layout: the engine core stays driver-free, and a
// host pays for persistence only when it asks for it.
//
//	eng, _ := engine.New(ctx, ...,
//		engine.WithCheckpointSaver(sqlite.Saver(dir)),
//	)
package sqlite

import (
	"path/filepath"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"
	lgcpsqlite "github.com/projanvil/langchain-golang/langgraph/checkpoint/sqlite"

	"github.com/projanvil/woca/internal/cpserde"
)

// Saver builds the sqlite checkpointer with one checkpoints database inside
// dir (the parent is created by the saver). The engine's default without a
// saver is the in-process MemorySaver; passing this makes interrupts and
// paused runs resumable across process restarts.
func Saver(dir string) (lgcheckpoint.Saver, error) {
	return lgcpsqlite.New(filepath.Join(dir, "checkpoints.db"), cpserde.NewSerializer())
}
