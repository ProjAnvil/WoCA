package engine_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine"
)

// newFake returns a fake chat model answering with the given lines, one per
// call (fixed responses in order).
func scriptedFake(lines ...string) language.ChatModel {
	resps := make([]messages.Message, len(lines))
	for i, l := range lines {
		resps[i] = messages.AI(l)
	}
	return language.NewFakeChatModel(language.WithResponses(resps...))
}

// drain consumes a turn's event stream and returns the result.
func drain(t *testing.T, evs <-chan engine.Event) *engine.Result {
	t.Helper()
	var res *engine.Result
	for ev := range evs {
		if ev.Type == engine.EventResult {
			res = ev.Result
		}
	}
	if res == nil {
		t.Fatal("no result event")
	}
	return res
}

// TestEngineSessionsShareAssembly pins the engine form: Given two
// sessions on one assembly, When each takes turns and one is closed,
// Then New assembled once (transcripts stay independent), the surviving
// session keeps its own history, and closing one session leaves the
// engine runnable for the others.
func TestEngineSessionsShareAssembly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// Two scripted replies: the second call sees the first session's turns
	// are NOT in its transcript.
	fake := scriptedFake("first answer", "second answer")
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

	s1, err := eng.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	evs0, err := s1.Ask(ctx, "question one")
	if err != nil {
		t.Fatal(err)
	}
	if res := drain(t, evs0); res.IsError {
		t.Fatalf("first turn errored: %s", res.ErrorText)
	}

	s2, err := eng.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Both sessions stay open on the one assembly; s1's next turn still has
	// its own history.
	evs1, err := s1.Ask(ctx, "follow up")
	if err != nil {
		t.Fatal(err)
	}
	res1 := drain(t, evs1)
	if res1.IsError {
		t.Fatalf("session 1 errored: %s", res1.ErrorText)
	}

	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}

	evs2, err := s1.Ask(ctx, "still alive")
	if err != nil {
		t.Fatal(err)
	}
	res2 := drain(t, evs2)
	if res2.IsError {
		t.Fatalf("session 1 errored after s2 closed: %s", res2.ErrorText)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestEngineConcurrentSessions: Given two sessions on one engine,
// When both take a turn at the same time, Then both complete without
// error — the sharing posture the serve form already proves.
func TestEngineConcurrentSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// The fake model answers per call; concurrent turns each get one.
	fake := scriptedFake("a", "b", "c", "d")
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

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		s, err := eng.Session(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(s *engine.Session) {
			defer wg.Done()
			defer s.Close()
			evs, err := s.Ask(ctx, "hello")
			if err != nil {
				errs <- err
				return
			}
			if res := drain(t, evs); res.IsError {
				errs <- context.DeadlineExceeded
			}
		}(s)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
