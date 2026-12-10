// The host event lane (spec 2026-12-09 §4.4): a context-scoped sink the
// ENGINE provides and hosts consume from inside their tools — the same
// ctx-service pattern as runexec's run executor. The engine injects the
// turn-scoped sink into the run context; a host tool calls
// EventSinkFrom(its invoke ctx).Emit(...) and the custom event lands on
// the Session's event stream (EventCustom on the wire). Nothing for the
// host to implement.

package engine

import (
	"context"
	"encoding/json"
	"errors"
)

// EventSink pushes host-chosen events onto the turn's stream. Emit
// marshals data into a CustomEvent; the sentinel errors let callers
// detect a missing sink and reserved type names.
type EventSink interface {
	Emit(typ string, data any) error
}

var (
	// ErrNoEventSink: no turn-scoped sink in the ctx (bare invocations
	// outside a Session run). Callers typically ignore this one.
	ErrNoEventSink = errors.New("engine: no event sink in context")
	// ErrReservedEventType: the chosen type collides with the engine's
	// own event vocabulary (the EventType constants).
	ErrReservedEventType = errors.New("engine: reserved event type")
)

type eventSinkKey struct{}

// WithEventSink stashes a sink onto ctx — the engine's injection point
// (hosts never need this; the ctx a tool receives already carries it).
func WithEventSink(ctx context.Context, sink EventSink) context.Context {
	return context.WithValue(ctx, eventSinkKey{}, sink)
}

// EventSinkFrom reads the turn-scoped sink. The returned sink is never
// nil: without one in ctx it reports ErrNoEventSink on Emit, so host
// tools skip the nil check.
func EventSinkFrom(ctx context.Context) EventSink {
	if s, ok := ctx.Value(eventSinkKey{}).(EventSink); ok {
		return s
	}
	return missingSink{}
}

type missingSink struct{}

func (missingSink) Emit(string, any) error { return ErrNoEventSink }

// reservedEventTypes are the engine's own wire names — hosts cannot
// shadow them.
var reservedEventTypes = map[string]bool{
	string(EventAssistant): true, string(EventUser): true, string(EventResult): true,
	string(EventToolStart): true, string(EventToolEnd): true, string(EventCustom): true,
}

// turnSink is the engine's per-turn sink: marshals, rejects reserved
// names, and delivers onto the events channel (send respects ctx
// cancellation).
type turnSink struct {
	ctx    context.Context
	events chan Event
}

func (s turnSink) Emit(typ string, data any) error {
	if typ == "" || reservedEventTypes[typ] {
		return ErrReservedEventType
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	send(s.ctx, s.events, Event{Type: EventCustom, Custom: &CustomEvent{Type: typ, Data: raw}})
	return nil
}
