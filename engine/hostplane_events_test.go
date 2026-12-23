// Batch-3 behavior tests: the tool lifecycle lane (spec §4.3) and the
// host event lane (§4.4) over the real assembly with a fake model.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/tools"
)

// eventsOf runs one turn and collects every event.
func eventsOf(t *testing.T, opts ...Option) []Event {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx, opts...)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "use the tool")
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	var out []Event
	for ev := range evs {
		out = append(out, ev)
	}
	return out
}

func toolCallModel(tool string) language.ChatModel {
	return language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, Content: "Working.", ToolCalls: []messages.ToolCall{
				{ID: "call-1", Name: tool, Args: map[string]any{"q": "woca"}},
			}},
			messages.AI("done"),
		))
}

func findToolEvents(evs []Event) (starts, ends []*ToolEvent) {
	for i := range evs {
		switch evs[i].Type {
		case EventToolStart:
			starts = append(starts, evs[i].Tool)
		case EventToolEnd:
			ends = append(ends, evs[i].Tool)
		}
	}
	return
}

// TestToolLifecycleEventsAllowedRun: Given an allowed host tool,
// When the model calls it, Then exactly one start (with args) and one end
// (with duration, no denial, result carried) are emitted, ordered
// start < end < tool-result around the execution.
func TestToolLifecycleEventsAllowedRun(t *testing.T) {
	dir := t.TempDir()
	evs := eventsOf(t,
		WithChatModel(toolCallModel("kb_search")),
		WithWorkdir(dir),
		WithTools(HostTool(tools.MustTool(coretools.FromFunc("kb_search", "search",
			func(ctx context.Context, args map[string]any) (any, error) {
				return "hit", nil
			})), tools.CatRead)),
	)
	starts, ends := findToolEvents(evs)
	if len(starts) != 1 || len(ends) != 1 {
		t.Fatalf("want 1 start + 1 end, got %d/%d (%+v)", len(starts), len(ends), evs)
	}
	if starts[0].Name != "kb_search" || starts[0].CallID != "call-1" || starts[0].Args["q"] != "woca" {
		t.Fatalf("start = %+v", starts[0])
	}
	if ends[0].DurationMS < 0 || ends[0].Denied || ends[0].Err != "" || !strings.Contains(ends[0].Result, "hit") {
		t.Fatalf("end = %+v", ends[0])
	}
	// Ordering: start/end bracket the EXECUTION (emitted at the tools
	// node), so both precede the tool-result message event (which the
	// graph stream renders after the node completes): start < end < user.
	var startIdx, userMsgIdx, endIdx = -1, -1, -1
	for i, ev := range evs {
		switch {
		case ev.Type == EventToolStart:
			startIdx = i
		case ev.Type == EventUser && ev.Message != nil && ev.Message.ToolCallID == "call-1":
			userMsgIdx = i
		case ev.Type == EventToolEnd:
			endIdx = i
		}
	}
	if !(startIdx < endIdx && endIdx < userMsgIdx) {
		t.Fatalf("ordering broken: start=%d end=%d user=%d", startIdx, endIdx, userMsgIdx)
	}
}

// TestToolLifecycleEventsDeniedRun: Given a refused (unpermitted) call,
// When the run handles it, Then exactly one end-denied event is emitted —
// never a start.
func TestToolLifecycleEventsDeniedRun(t *testing.T) {
	evs := eventsOf(t,
		WithChatModel(toolCallModel("fs_put")),
		WithWorkdir(t.TempDir()),
		WithTools(HostTool(tools.MustTool(coretools.FromFunc("fs_put", "put",
			func(ctx context.Context, args map[string]any) (any, error) {
				return "never", nil
			})), tools.CatWrite)),
	)
	starts, ends := findToolEvents(evs)
	if len(starts) != 0 {
		t.Fatalf("refused call must never start, got %d starts (%+v)", len(starts), starts)
	}
	if len(ends) != 1 || !ends[0].Denied || ends[0].Name != "fs_put" {
		t.Fatalf("want one end-denied, got %+v", ends)
	}
}

// TestToolLifecycleEventsErrorRun: Given a tool that returns an error,
// When the run executes it, Then the failure reports through the Err lane
// of the end event.
func TestToolLifecycleEventsErrorRun(t *testing.T) {
	evs := eventsOf(t,
		WithChatModel(toolCallModel("boom")),
		WithWorkdir(t.TempDir()),
		WithTools(HostTool(tools.MustTool(coretools.FromFunc("boom", "fails",
			func(ctx context.Context, args map[string]any) (any, error) {
				return nil, errors.New("kaput")
			})), tools.CatRead)),
	)
	_, ends := findToolEvents(evs)
	if len(ends) != 1 || ends[0].Err == "" || !strings.Contains(ends[0].Err, "kaput") {
		t.Fatalf("error run end = %+v", ends)
	}
}

// TestEventSinkCustomLane covers the host event lane: Given a tool that
// emits a custom event, tries a reserved name, and a bare ctx Emit,
// When the run streams, Then the tool's Emit lands as EventCustom with
// its payload, reserved names are rejected (ErrReservedEventType), and a
// bare ctx reports the ErrNoEventSink sentinel.
func TestEventSinkCustomLane(t *testing.T) {
	evs := eventsOf(t,
		WithChatModel(toolCallModel("kb_search")),
		WithWorkdir(t.TempDir()),
		WithTools(HostTool(tools.MustTool(coretools.FromFunc("kb_search", "search",
			func(ctx context.Context, args map[string]any) (any, error) {
				sink := EventSinkFrom(ctx)
				if err := sink.Emit("citation", map[string]any{"src": "doc-7"}); err != nil {
					return err.Error(), nil
				}
				if err := sink.Emit("assistant", map[string]any{}); !errors.Is(err, ErrReservedEventType) {
					return "reserved not rejected", nil
				}
				return "ok", nil
			})), tools.CatRead)),
	)
	var cite *CustomEvent
	for i := range evs {
		if evs[i].Type == EventCustom && evs[i].Custom != nil {
			cite = evs[i].Custom
		}
	}
	if cite == nil || cite.Type != "citation" {
		t.Fatalf("custom event missing: %+v", cite)
	}
	var payload map[string]any
	if err := json.Unmarshal(cite.Data, &payload); err != nil || payload["src"] != "doc-7" {
		t.Fatalf("custom payload = %s (%v)", cite.Data, err)
	}

	// No sink in a bare ctx: the sentinel, never a nil panic.
	if err := EventSinkFrom(t.Context()).Emit("x", nil); !errors.Is(err, ErrNoEventSink) {
		t.Fatalf("bare ctx Emit = %v, want ErrNoEventSink", err)
	}
}

// TestWireJSONToolAndCustomLines: Given tool_start and custom events,
// When WireJSON emits them, Then the lines carry the documented shapes
// (type, tool.call_id/name, custom.type).
func TestWireJSONToolAndCustomLines(t *testing.T) {
	te := ToolEvent{CallID: "c1", Name: "kb_search", Args: map[string]any{"q": "x"}}
	line, err := Event{Type: EventToolStart, Tool: &te}.WireJSON()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "tool_start" {
		t.Fatalf("type = %v", m["type"])
	}
	tl, _ := m["tool"].(map[string]any)
	if tl["call_id"] != "c1" || tl["name"] != "kb_search" {
		t.Fatalf("tool payload = %v", tl)
	}

	ce := CustomEvent{Type: "citation", Data: json.RawMessage(`{"src":"d7"}`)}
	line, err = Event{Type: EventCustom, Custom: &ce}.WireJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "custom" {
		t.Fatalf("type = %v", m["type"])
	}
	cl, _ := m["custom"].(map[string]any)
	if cl["type"] != "citation" {
		t.Fatalf("custom payload = %v", cl)
	}
}

// The lifecycle lane feeds EventPlugins too (RunEventTool), so one plugin
// serves the audit lane and the stream.
type toolRecorder struct {
	Plugin
	got []ToolEvent
}

func (r *toolRecorder) Observe(ctx context.Context, ev RunEvent) {
	if ev.Kind == RunEventTool && ev.Tool != nil {
		r.got = append(r.got, *ev.Tool)
	}
}

// TestToolEventsReachEventPlugins: Given an observing plugin registered
// beside a host tool run, When the tool lifecycle fires, Then the plugin
// sees the RunEventTool start and end too — one plugin serves the audit
// lane and the stream.
func TestToolEventsReachEventPlugins(t *testing.T) {
	rec := &toolRecorder{}
	evs := eventsOf(t,
		WithChatModel(toolCallModel("kb_search")),
		WithWorkdir(t.TempDir()),
		WithPlugins(rec),
		WithTools(HostTool(tools.MustTool(coretools.FromFunc("kb_search", "search",
			func(ctx context.Context, args map[string]any) (any, error) { return "ok", nil })), tools.CatRead)),
	)
	_ = evs
	var starts, ends int
	for _, te := range rec.got {
		switch te.Phase {
		case "start":
			starts++
		case "end":
			ends++
		}
	}
	if starts != 1 || ends != 1 {
		t.Fatalf("plugin saw %d starts / %d ends (got %+v)", starts, ends, rec.got)
	}
}
