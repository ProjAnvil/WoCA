package worker

// Gap tests: default worker id, the prompt path (config snapshot → model
// turn → delta), mirror failure logging, the Run loop's error backoff, and
// snapshot parsing.

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/wocadb"
)

// Given a worker built without an explicit id, When New runs, Then a
// default id is minted.
func TestNewDefaultsWorkerID(t *testing.T) {
	if w := New(Config{Logger: zerolog.Nop()}); w == nil || w.id == "" {
		t.Fatal("New should mint a default worker id")
	}
}

// Given an enqueued run with a plain prompt snapshot, When the worker
// steps, Then the ledger replay carries run_started, delta, and done
// with non-empty delta payloads.
func TestWorkerExecutesPromptFromSnapshot(t *testing.T) {
	w, ledger, _ := newWorkerFixture(t, "worker-reply")
	if err := ledger.Enqueue(t.Context(), runstate.Run{
		RunID: "r-prompt", SessionID: "s-prompt", ThreadID: "th-prompt",
		ConfigSnapshot: `{"prompt":"say something"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	events, err := ledger.Replay(t.Context(), "r-prompt", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, ev := range events {
		kinds[ev.Kind] = true
	}
	if !kinds["run_started"] || !kinds["delta"] || !kinds["done"] {
		t.Fatalf("mirrored kinds = %v", kinds)
	}
	for _, ev := range events {
		if ev.Kind == "delta" && ev.Payload == "" {
			t.Fatal("delta event carries no text")
		}
	}
}

// Given an empty snapshot, malformed JSON, and a full snapshot, When
// ParseSnapshot runs on each, Then empty parses to a zero snapshot,
// bad JSON errors, and the full snapshot parses its fields.
func TestParseSnapshotBranches(t *testing.T) {
	if got, err := runstate.ParseSnapshot(""); err != nil || got.Prompt != "" {
		t.Fatalf("empty snapshot = %q, %v", got.Prompt, err)
	}
	if _, err := runstate.ParseSnapshot("{not json"); err == nil {
		t.Fatal("bad json should error")
	}
	snap, err := runstate.ParseSnapshot(`{"prompt":"hello","workspace":"/w","session_id":"s1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Prompt != "hello" || snap.Workspace != "/w" || snap.SessionID != "s1" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

// Given an unmarshalable payload emitted at an unknown run, When
// emitAndMirror runs, Then the payload degrades to {} and the mirror
// failure is logged without crashing.
func TestEmitAndMirrorDegradedPaths(t *testing.T) {
	_, ledger, _ := newWorkerFixture(t, "x")
	w := New(Config{Ledger: ledger, Logger: zerolog.Nop(), ID: "w"})
	// Unmarshalable payload degrades to {}; the append targets an unknown
	// run, so the mirror failure is logged without crashing.
	w.emitAndMirror(t.Context(), "no-such-run", "delta", map[string]any{"ch": make(chan int)})
}

// Given a closed ledger making every claim fail, When the Run loop
// executes until cancellation, Then it backs off for the one-second
// window and exits cleanly with no error.
func TestRunLoopBacksOffOnStepError(t *testing.T) {
	db, err := wocadb.Open("sqlite:" + filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := runstate.New(db)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.New(agent.Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("x"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "t",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A closed ledger makes every claim fail; the loop must back off for
	// the one-second window and exit cleanly on cancellation.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	w := New(Config{Ledger: ledger, Agent: a, Logger: zerolog.Nop(), ID: "w"})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(1500*time.Millisecond, cancel)
	start := time.Now()
	if err := w.Run(ctx); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if time.Since(start) < time.Second {
		t.Fatal("Run should have gone through the backoff window")
	}
}
