package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/storage/sqlite"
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

// TestSaverCheckpointRoundTrip pins the persistence contract end to end:
// Put stores a checkpoint through woca's typed serde, GetTuple reads the
// latest back with the channel values intact, DeleteThread cleans up.
func TestSaverCheckpointRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := sqlite.Saver(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := s.(interface{ Close() }); ok {
		defer c.Close()
	}
	ctx := t.Context()

	cp := lgcheckpoint.Checkpoint{
		V: 1, ID: lgcheckpoint.NewID(1), TS: time.Now(),
		ChannelValues: map[string]any{"messages": []string{"hello", "world"}},
	}
	stored, err := s.Put(ctx, lgcheckpoint.Config{ThreadID: "t-roundtrip"}, cp,
		lgcheckpoint.Metadata{Source: "loop", Step: 0, RunID: "run-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CheckpointID == "" {
		t.Fatal("Put returned no checkpoint id")
	}

	got, err := s.GetTuple(ctx, lgcheckpoint.Config{ThreadID: "t-roundtrip"})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("GetTuple found nothing")
	}
	msgs, _ := got.Checkpoint.ChannelValues["messages"].([]string)
	if len(msgs) != 2 || msgs[0] != "hello" {
		t.Fatalf("round-tripped values = %+v", got.Checkpoint.ChannelValues)
	}
	if got.Metadata.RunID != "run-1" {
		t.Fatalf("metadata = %+v", got.Metadata)
	}

	if err := s.DeleteThread(ctx, "t-roundtrip"); err != nil {
		t.Fatal(err)
	}
	if again, err := s.GetTuple(ctx, lgcheckpoint.Config{ThreadID: "t-roundtrip"}); err != nil || again != nil {
		t.Fatalf("after DeleteThread = %+v, %v", again, err)
	}
}
