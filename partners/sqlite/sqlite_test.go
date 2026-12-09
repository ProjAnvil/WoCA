package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/sqlite"
)

// TestSaverBuildsDatabase pins the construction contract: one checkpoints.db
// inside the given directory.
func TestSaverBuildsDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := sqlite.Saver(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := s.(interface{ Close() }); ok {
		defer c.Close()
	}
	if _, err := os.Stat(filepath.Join(dir, "checkpoints.db")); err != nil {
		t.Fatalf("checkpoints.db missing: %v", err)
	}
}

// TestHostRunsWithSqliteSaver is the host-integration proof: an engine built
// with the partner's saver runs a real turn (fake model) with the durable
// checkpoint wired — the import-cost promise delivered end to end.
func TestHostRunsWithSqliteSaver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	saver, err := sqlite.Saver(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := saver.(interface{ Close() }); ok {
		defer c.Close()
	}

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	eng, err := engine.New(ctx,
		engine.WithChatModel(language.NewFakeChatModel(language.WithResponses(messages.AI("persisted ok")))),
		engine.WithWorkdir(t.TempDir()),
		engine.WithCheckpointSaver(saver),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	s, err := eng.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "say hi")
	if err != nil {
		t.Fatal(err)
	}
	var result *engine.Result
	for ev := range evs {
		if ev.Type == engine.EventResult {
			result = ev.Result
		}
	}
	if result == nil || result.IsError || result.Text != "persisted ok" {
		t.Fatalf("result = %+v", result)
	}
}
