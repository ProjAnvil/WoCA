package engine

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/projanvil/woca/engine/logging"
)

// transformFnPlugin implements EventTransformer with an injectable
// function (identity pass-through when nil) — one type covering the
// filter/rewrite/inject/chain fixtures below.
type transformFnPlugin struct {
	name string
	fn   func(context.Context, RunEvent) []RunEvent
}

func (p *transformFnPlugin) Name() string { return p.name }

func (p *transformFnPlugin) TransformEvent(ctx context.Context, ev RunEvent) []RunEvent {
	if p.fn == nil {
		return []RunEvent{ev}
	}
	return p.fn(ctx, ev)
}

// observingTransformer implements BOTH EventTransformer and EventPlugin:
// it transforms the stream and records what its own Observe receives.
type observingTransformer struct {
	fn func(context.Context, RunEvent) []RunEvent

	mu   sync.Mutex
	seen []RunEvent
}

func (p *observingTransformer) Name() string { return "observing-transformer" }

func (p *observingTransformer) TransformEvent(ctx context.Context, ev RunEvent) []RunEvent {
	if p.fn == nil {
		return []RunEvent{ev}
	}
	return p.fn(ctx, ev)
}

func (p *observingTransformer) Observe(_ context.Context, ev RunEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, ev)
}

func (p *observingTransformer) snapshot() []RunEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]RunEvent(nil), p.seen...)
}

// withMessageText returns a copy of ev whose message carries text (a
// fresh Message pointer — transformers must never mutate the event they
// received in place).
func withMessageText(ev RunEvent, text string) RunEvent {
	c := *ev.Message
	c.Content = text
	ev.Message = &c
	return ev
}

// runTransformedQuery runs one Query turn with the given plugins plus a
// recording observer, and returns the drained channel events alongside
// the observer's RunEvent snapshot — both consumers of one turn.
func runTransformedQuery(t *testing.T, ps ...Plugin) (channel []Event, observed []RunEvent) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	url, _ := capturingAnthropic(t)
	rec := &recordingPlugin{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	opts := append(engineTestOptions(url, append(append([]Plugin(nil), ps...), rec)...), WithWorkdir(mustTempDir(t)))
	s, err := Query(ctx, "say hi", opts...)
	if err != nil {
		t.Fatal(err)
	}
	for ev := range s.Events() {
		channel = append(channel, ev)
	}
	return channel, rec.snapshot()
}

// assistantContents returns the text contents of the channel's assistant
// events, in stream order.
func assistantContents(evs []Event) []string {
	var out []string
	for _, ev := range evs {
		if ev.Type == EventAssistant && ev.Message != nil {
			out = append(out, ev.Message.Content)
		}
	}
	return out
}

// observedMessages returns the message RunEvents the observer saw, in
// stream order.
func observedMessages(evs []RunEvent) []RunEvent {
	var out []RunEvent
	for _, ev := range evs {
		if ev.Kind == RunEventMessage {
			out = append(out, ev)
		}
	}
	return out
}

// TestEventTransformerPassThroughLeavesStreamUnchanged: given one
// EventTransformer that returns every event unchanged next to a recording
// observer, when Query runs a turn, then both consumers see the untouched
// stream — the assistant text arrives whole on the channel and the
// observer sees run_start, the message, and run_end in order.
func TestEventTransformerPassThroughLeavesStreamUnchanged(t *testing.T) {
	channel, observed := runTransformedQuery(t, &transformFnPlugin{name: "identity"})

	if got := assistantContents(channel); len(got) != 1 || got[0] != "hello from fake" {
		t.Fatalf("channel assistant contents = %q, want [hello from fake]", got)
	}
	res := channel[len(channel)-1]
	if res.Type != EventResult || res.Result == nil || res.Result.IsError {
		t.Fatalf("terminal channel event = %+v, want a success result", res)
	}
	if len(observed) != 3 {
		t.Fatalf("observer saw %d events, want 3: %+v", len(observed), observed)
	}
	for i, want := range []RunEventKind{RunEventStart, RunEventMessage, RunEventEnd} {
		if observed[i].Kind != want {
			t.Fatalf("observer event %d kind = %q, want %q", i, observed[i].Kind, want)
		}
	}
	if msg := observedMessages(observed); len(msg) != 1 || msg[0].Message.Content != "hello from fake" {
		t.Fatalf("observer message = %+v, want the untouched text", msg)
	}
}

// TestEventTransformerFiltersMessageEvents: given an EventTransformer
// that drops every message event (returns nil), when Query runs a turn,
// then the Events channel never carries the assistant message (only the
// result event streams) and the observer never sees a message RunEvent —
// the filter ran before both consumers.
func TestEventTransformerFiltersMessageEvents(t *testing.T) {
	dropMessages := &transformFnPlugin{name: "dropper", fn: func(_ context.Context, ev RunEvent) []RunEvent {
		if ev.Kind == RunEventMessage {
			return nil
		}
		return []RunEvent{ev}
	}}
	channel, observed := runTransformedQuery(t, dropMessages)

	for _, ev := range channel {
		if ev.Type == EventAssistant || ev.Type == EventUser {
			t.Fatalf("channel carried a message event after the filter: %+v", ev)
		}
	}
	if len(channel) != 1 || channel[0].Type != EventResult {
		t.Fatalf("channel events = %+v, want only the result", channel)
	}
	if msgs := observedMessages(observed); len(msgs) != 0 {
		t.Fatalf("observer saw %d message events after the filter, want 0", len(msgs))
	}
	for _, ev := range observed {
		if ev.Kind != RunEventStart && ev.Kind != RunEventEnd {
			t.Fatalf("observer saw kind %q after the filter, want only start/end", ev.Kind)
		}
	}
}

// TestEventTransformerRewritesMessageForBothConsumers: given an
// EventTransformer that truncates message text, when Query runs a turn,
// then BOTH the Events channel and the observing plugin see the truncated
// value — one post-transform fact source for every consumer — while the
// terminal result still carries the transcript's real text (the
// transformation shapes the event stream, not the run).
func TestEventTransformerRewritesMessageForBothConsumers(t *testing.T) {
	truncate := &transformFnPlugin{name: "truncator", fn: func(_ context.Context, ev RunEvent) []RunEvent {
		if ev.Kind == RunEventMessage && ev.Message != nil && len(ev.Message.Content) > 5 {
			return []RunEvent{withMessageText(ev, ev.Message.Content[:5]+"…")}
		}
		return []RunEvent{ev}
	}}
	channel, observed := runTransformedQuery(t, truncate)

	if got := assistantContents(channel); len(got) != 1 || got[0] != "hello…" {
		t.Fatalf("channel assistant contents = %q, want [hello…]", got)
	}
	if msg := observedMessages(observed); len(msg) != 1 || msg[0].Message.Content != "hello…" {
		t.Fatalf("observer message = %+v, want the same truncated text", msg)
	}
	res := channel[len(channel)-1]
	if res.Result == nil || res.Result.Text != "hello from fake" {
		t.Fatalf("result text = %q, want the untouched transcript text", res.Result.Text)
	}
}

// TestEventTransformerInjectsEventsInOrder: given an EventTransformer
// that expands the message event into two (first/second), when Query runs
// a turn, then both injected events flow downstream in order — the
// channel streams two assistant events and the observer sees two message
// RunEvents, first before second on both lanes.
func TestEventTransformerInjectsEventsInOrder(t *testing.T) {
	twin := &transformFnPlugin{name: "twinning", fn: func(_ context.Context, ev RunEvent) []RunEvent {
		if ev.Kind != RunEventMessage {
			return []RunEvent{ev}
		}
		return []RunEvent{withMessageText(ev, "first"), withMessageText(ev, "second")}
	}}
	channel, observed := runTransformedQuery(t, twin)

	if got := assistantContents(channel); len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("channel assistant contents = %q, want [first second]", got)
	}
	msgs := observedMessages(observed)
	if len(msgs) != 2 || msgs[0].Message.Content != "first" || msgs[1].Message.Content != "second" {
		t.Fatalf("observer messages = %+v, want [first second]", msgs)
	}
}

// TestEventTransformersChainInRegistrationOrder: given two
// EventTransformers registered A then B, each appending its mark to
// message text, when Query runs a turn, then A's mark lands before B's —
// the first registered transformer runs first and B composes on A's
// output.
func TestEventTransformersChainInRegistrationOrder(t *testing.T) {
	marker := func(mark string) *transformFnPlugin {
		return &transformFnPlugin{name: "marker-" + mark, fn: func(_ context.Context, ev RunEvent) []RunEvent {
			if ev.Kind != RunEventMessage {
				return []RunEvent{ev}
			}
			return []RunEvent{withMessageText(ev, ev.Message.Content+" +"+mark)}
		}}
	}
	channel, observed := runTransformedQuery(t, marker("a"), marker("b"))

	want := "hello from fake +a +b"
	if got := assistantContents(channel); len(got) != 1 || got[0] != want {
		t.Fatalf("channel assistant contents = %q, want [%s]", got, want)
	}
	if msg := observedMessages(observed); len(msg) != 1 || msg[0].Message.Content != want {
		t.Fatalf("observer message = %+v, want %q", msg, want)
	}
}

// TestPanickingEventTransformerFailsOpen: given an EventTransformer that
// panics on message events, when Query runs a turn, then the run
// completes and BOTH consumers see the original untransformed message —
// a broken transformer never kills the run it observes (fail-open to the
// untransformed event).
func TestPanickingEventTransformerFailsOpen(t *testing.T) {
	exploding := &transformFnPlugin{name: "exploding", fn: func(_ context.Context, ev RunEvent) []RunEvent {
		if ev.Kind == RunEventMessage {
			panic("transformer exploded")
		}
		return []RunEvent{ev}
	}}
	channel, observed := runTransformedQuery(t, exploding)

	res := channel[len(channel)-1]
	if res.Type != EventResult || res.Result == nil || res.Result.IsError {
		t.Fatalf("terminal channel event = %+v, want a success result (the panic must not fail the run)", res)
	}
	if got := assistantContents(channel); len(got) != 1 || got[0] != "hello from fake" {
		t.Fatalf("channel assistant contents = %q, want the original text", got)
	}
	if msg := observedMessages(observed); len(msg) != 1 || msg[0].Message.Content != "hello from fake" {
		t.Fatalf("observer message = %+v, want the original untransformed event", msg)
	}
}

// TestEventDispatchSeamZeroTransformersPassesOriginal: given the
// dispatch seam with no configured transformers, when one event passes
// through, then the deliver callback fires exactly once with the original
// event — no chain call, no rewrite (the nil-gate keeps the
// zero-transformer path byte-identical).
func TestEventDispatchSeamZeroTransformersPassesOriginal(t *testing.T) {
	s := &Session{}
	ev := RunEvent{Kind: RunEventStart, Prompt: "untouched", RunID: "run-1"}

	var got []RunEvent
	s.applyEventTransformers(t.Context(), ev, func(out RunEvent) { got = append(got, out) })

	if len(got) != 1 {
		t.Fatalf("deliver fired %d times, want exactly 1", len(got))
	}
	if got[0] != ev {
		t.Fatalf("delivered event = %+v, want the original %+v", got[0], ev)
	}
}

// TestEventDispatchSeamRecoversPanicToUntransformedEvent: given the
// dispatch seam with one panicking transformer, when an event passes
// through, then the panic is recovered and deliver fires once with the
// event the transformer received — untransformed.
func TestEventDispatchSeamRecoversPanicToUntransformedEvent(t *testing.T) {
	lvl, err := logging.ParseLevel("error")
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{
		eng: &Engine{log: logging.NewConsole(io.Discard, lvl)},
		eventTransformers: []EventTransformer{
			&transformFnPlugin{name: "explode", fn: func(context.Context, RunEvent) []RunEvent {
				panic("boom")
			}},
		},
	}
	ev := RunEvent{Kind: RunEventMessage, RunID: "run-1", Message: &Message{Role: "assistant", Content: "original"}}

	var got []RunEvent
	s.applyEventTransformers(t.Context(), ev, func(out RunEvent) { got = append(got, out) })

	if len(got) != 1 || got[0].Message == nil || got[0].Message.Content != "original" {
		t.Fatalf("delivered events = %+v, want the untransformed original", got)
	}
}

// TestPluginObservesItsOwnTransformedEvents: given one plugin implementing
// BOTH EventTransformer and EventPlugin, when Query runs a turn, then its
// Observe receives exactly the transformed events in stream order — the
// chain runs before the fan-out, so a transforming observer never sees
// its own input.
func TestPluginObservesItsOwnTransformedEvents(t *testing.T) {
	p := &observingTransformer{fn: func(_ context.Context, ev RunEvent) []RunEvent {
		if ev.Kind == RunEventMessage && ev.Message != nil {
			return []RunEvent{withMessageText(ev, "shaped")}
		}
		return []RunEvent{ev}
	}}
	channel, observed := runTransformedQuery(t, p)

	if got := assistantContents(channel); len(got) != 1 || got[0] != "shaped" {
		t.Fatalf("channel assistant contents = %q, want [shaped]", got)
	}
	seen := p.snapshot()
	if len(seen) != len(observed) {
		t.Fatalf("transforming observer saw %d events, recorder saw %d — same stream, same count", len(seen), len(observed))
	}
	for i, want := range []RunEventKind{RunEventStart, RunEventMessage, RunEventEnd} {
		if seen[i].Kind != want {
			t.Fatalf("observed event %d kind = %q, want %q", i, seen[i].Kind, want)
		}
	}
	if msg := observedMessages(seen); len(msg) != 1 || msg[0].Message.Content != "shaped" {
		t.Fatalf("Observe received %+v, want the transformed message", msg)
	}
}

// TestEventTransformerCapabilityExtraction: given plugins implementing
// EventTransformer next to a name-only plugin, when the capability
// extraction runs, then exactly the implementing plugins join the
// transformer view, in registration order (the toolGuardsOf pattern).
func TestEventTransformerCapabilityExtraction(t *testing.T) {
	ps := []Plugin{&transformFnPlugin{name: "a"}, nameOnlyPlugin{}, &transformFnPlugin{name: "b"}}
	got := eventTransformersOf(ps)
	if len(got) != 2 {
		t.Fatalf("eventTransformersOf extracted %d transformers, want 2", len(got))
	}
	if got[0].Name() != "a" || got[1].Name() != "b" {
		t.Fatalf("extraction order = [%s %s], want [a b] (registration order)", got[0].Name(), got[1].Name())
	}
}
