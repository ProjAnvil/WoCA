package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine"
)

// TestEngineDefaultMemory pins the embedded default: an engine built with no
// memory wiring still carries a working in-memory engine (the /memory tool
// surface answers from it), and WithoutMemory opts out.
func TestEngineDefaultMemory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	fake := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	eng, err := engine.New(ctx,
		engine.WithChatModel(fake),
		engine.WithWorkdir(t.TempDir()),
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

	if got := eng.MemoryEngineDescription(); got == "" {
		t.Fatal("no memory engine wired (want the in-memory default)")
	} else if got != "in-memory (process lifetime)" {
		t.Fatalf("memory engine = %q, want the in-memory default", got)
	}

	// The opt-out: no engine at all.
	eng2, err := engine.New(ctx,
		engine.WithChatModel(fake),
		engine.WithWorkdir(t.TempDir()),
		engine.WithoutMemory(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	s2, err := eng2.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got := eng2.MemoryEngineDescription(); got != "" {
		t.Fatalf("WithoutMemory still wires %q", got)
	}
}
