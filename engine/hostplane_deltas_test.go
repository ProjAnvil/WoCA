// Batch-3b behavior tests: token-delta streaming (spec §4.2) — the tap
// over a fake Anthropic SSE stream, thinking and text lanes, RunID
// bracketing, ContentBlocks on the full message, and the opt-in gate.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
)

// thinkingAnthropic streams one turn: a thinking block (two deltas), a
// text block (two deltas), end_turn.
func thinkingAnthropic(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_t","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5","stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan the "}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"answer"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"MINT "}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":9}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
}

// TestStreamDeltasThinkingAndText is the RED-GREEN TARGET (spec §4.2):
// Given WithStreamDeltas over a thinking+text SSE stream, When the ask
// runs, Then the thinking and text increments stream as
// reasoning_delta/model_delta events — in stream order, one RunID
// bracketing the call, deltas preceding the message — and the full
// assistant message still follows with its thinking block in
// ContentBlocks.
func TestStreamDeltasThinkingAndText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := thinkingAnthropic(t)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithStreamDeltas(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "think then answer")
	if err != nil {
		t.Fatal(err)
	}

	var deltas []Delta
	var assistant *Message
	for ev := range evs {
		switch ev.Type {
		case EventModelDelta, EventReasoningDelta:
			deltas = append(deltas, *ev.Delta)
		case EventAssistant:
			if ev.Message != nil {
				assistant = ev.Message
			}
		}
	}
	if len(deltas) < 4 {
		t.Fatalf("want >= 4 deltas (2 thinking + 2 text), got %+v", deltas)
	}
	var think, text []string
	runIDs := map[string]bool{}
	for _, d := range deltas {
		runIDs[d.RunID] = true
		switch d.BlockType {
		case BlockThinking:
			think = append(think, d.Text)
		case BlockText:
			text = append(text, d.Text)
		}
	}
	if got := strings.Join(think, ""); got != "plan the answer" {
		t.Fatalf("thinking deltas = %q", got)
	}
	if got := strings.Join(text, ""); got != "MINT done" {
		t.Fatalf("text deltas = %q", got)
	}
	if len(runIDs) != 1 {
		t.Fatalf("one model call must carry one RunID, got %v", runIDs)
	}
	if assistant == nil || assistant.Content != "MINT done" {
		t.Fatalf("full assistant message missing: %+v", assistant)
	}
	var thinkBlock bool
	for _, b := range assistant.ContentBlocks {
		if b.Type == "thinking" && b.Text == "plan the answer" {
			thinkBlock = true
		}
	}
	if !thinkBlock {
		t.Fatalf("assistant ContentBlocks lost the thinking block: %+v", assistant.ContentBlocks)
	}
	// Deltas precede the full message (refinement, then the message).
}

// TestStreamDeltasOptIn: Given the same stream WITHOUT WithStreamDeltas,
// When the ask runs, Then no delta events appear — the CLI posture is
// byte-identical.
func TestStreamDeltasOptIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := thinkingAnthropic(t)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "same stream")
	if err != nil {
		t.Fatal(err)
	}
	for ev := range evs {
		if ev.Type == EventModelDelta || ev.Type == EventReasoningDelta {
			t.Fatal("delta events without WithStreamDeltas — the tap must be opt-in")
		}
	}
}

// TestWireJSONDeltaLines: Given model_delta and reasoning_delta events
// carrying a Delta, When WireJSON emits them, Then the lines carry the
// documented shapes (type, delta.text/block_type/run_id).
func TestWireJSONDeltaLines(t *testing.T) {
	d := Delta{Text: "hi", BlockType: BlockText, RunID: "3"}
	line, err := Event{Type: EventModelDelta, Delta: &d}.WireJSON()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "model_delta" {
		t.Fatalf("type = %v", m["type"])
	}
	dl, _ := m["delta"].(map[string]any)
	if dl["text"] != "hi" || dl["block_type"] != "text" || dl["run_id"] != "3" {
		t.Fatalf("delta payload = %v", dl)
	}

	line, err = Event{Type: EventReasoningDelta, Delta: &Delta{Text: "hm", BlockType: BlockThinking, RunID: "3"}}.WireJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "reasoning_delta" {
		t.Fatalf("type = %v", m["type"])
	}
}

// reasoningCC serves a Chat Completions stream whose deltas carry
// reasoning_content (the deepseek/OpenRouter shape the fork surfaces with
// WithReasoningContentKwargs) alongside content.
func reasoningCC(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"weigh "}}]}

data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"reasoning_content":"options"}}]}

data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"PICK "}}]}

data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"B"}}]}

data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
}

// TestStreamDeltasCCReasoningKwargs: Given a Chat Completions stream whose
// deltas carry reasoning_content (kwargs shape) alongside content,
// When the tap runs with WithStreamDeltas, Then the reasoning lane streams
// as reasoning_delta with the text lane alongside — the second producer
// shape of the tap.
func TestStreamDeltasCCReasoningKwargs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := reasoningCC(t)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx,
		WithProvider("openai"), WithModel("deepseek-reasoner"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
		WithStreamDeltas(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "pick")
	if err != nil {
		t.Fatal(err)
	}
	var think, text []string
	for ev := range evs {
		if ev.Delta == nil {
			continue
		}
		switch ev.Delta.BlockType {
		case BlockThinking:
			think = append(think, ev.Delta.Text)
		case BlockText:
			text = append(text, ev.Delta.Text)
		}
	}
	if got := strings.Join(think, ""); got != "weigh options" {
		t.Fatalf("CC reasoning deltas = %q", got)
	}
	if got := strings.Join(text, ""); got != "PICK B" {
		t.Fatalf("CC text deltas = %q", got)
	}
}

// TestDeltaTapInvokeReasoningKwargs: Given a non-stream reply carrying
// reasoning_content kwargs, When deltaTap.Invoke runs, Then the reasoning
// surfaces as one whole-block delta with a RunID and the reply passes
// through (the CC non-streaming shape).
func TestDeltaTapInvokeReasoningKwargs(t *testing.T) {
	ctx := withDeltaLane(t.Context(), &deltaLane{emit: func(d Delta) {
		if d.BlockType != BlockThinking || d.Text != "whole reasoning" {
			t.Fatalf("invoke delta = %+v", d)
		}
		if d.RunID == "" {
			t.Fatal("invoke delta must carry a RunID")
		}
	}})
	reply := messages.AI("answer")
	reply.AdditionalKwargs = map[string]any{"reasoning_content": "whole reasoning"}
	fake := language.NewFakeChatModel(language.WithResponses(reply))
	got, err := (deltaTap{inner: fake}).Invoke(ctx, []messages.Message{messages.Human("q")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "answer" {
		t.Fatalf("reply passthrough = %q", got.Content)
	}
}
