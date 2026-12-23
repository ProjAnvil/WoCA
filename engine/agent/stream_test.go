package agent

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// Given two text chunks,
// When MergeStreamChunks accumulates them,
// Then the content concatenates.
func TestMergeStreamChunksText(t *testing.T) {
	var full messages.Message
	MergeStreamChunks(&full, messages.AI("hello "))
	MergeStreamChunks(&full, messages.AI("world"))
	if full.Content != "hello world" {
		t.Fatalf("content = %q", full.Content)
	}
}

// Given assembled tool calls where a later chunk reuses the same ID,
// When MergeStreamChunks accumulates,
// Then the same-ID calls merge into one with combined args.
func TestMergeStreamChunksToolCalls(t *testing.T) {
	var full messages.Message
	MergeStreamChunks(&full, messages.AI(""))
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
		{ID: "1", Name: "Bash", Args: map[string]any{"command": "ls"}},
	}})
	// A later chunk with the same ID merges args.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
		{ID: "1", Name: "Bash", Args: map[string]any{"timeout_ms": 1000}},
	}})
	if len(full.ToolCalls) != 1 {
		t.Fatalf("tool calls = %+v", full.ToolCalls)
	}
	call := full.ToolCalls[0]
	if call.Args["command"] != "ls" || call.Args["timeout_ms"] != 1000 {
		t.Fatalf("merged args = %+v", call.Args)
	}
}

// TestMergeStreamChunksToolCallFragmentsAssemble: given langchain v0.16.0
// slice-only streaming (openai chat-completions shape — the first slice
// seeds id/name, later slices carry args-only fragments keyed by Index),
// When the fragments merge and the stream finishes,
// Then the consumer derives one assembled ToolCalls entry from the slices,
// and finishing strips the accumulator blocks.
func TestMergeStreamChunksToolCallFragmentsAssemble(t *testing.T) {
	var full messages.Message
	// langchain v0.16.0 slice-only streaming: providers emit incremental
	// ToolCallChunkBlock slices and never re-emit assembled calls — the
	// consumer derives ToolCalls from the slices. openai chat-completions
	// shape: the first slice seeds id/name, later slices carry args-only
	// fragments keyed by Index.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.ToolCallChunkBlock{ID: "call_1", Name: "bash", Args: `{"command":"ec`, Index: 0},
	}})
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.ToolCallChunkBlock{Args: `ho hi"}`, Index: 0},
	}})
	if len(full.ContentBlocks) != 2 {
		t.Fatalf("ContentBlocks = %+v, want the two accumulating fragments", full.ContentBlocks)
	}
	if len(full.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %+v, want one assembled call", full.ToolCalls)
	}
	call := full.ToolCalls[0]
	if call.ID != "call_1" || call.Name != "bash" || call.Args["command"] != "echo hi" {
		t.Fatalf("assembled call = %+v", call)
	}
	// Finishing the stream strips the accumulator blocks.
	FinishToolCallMerge(&full)
	if len(full.ContentBlocks) != 0 {
		t.Fatalf("ContentBlocks = %+v, want fragments dropped after finish", full.ContentBlocks)
	}
}

// TestMergeStreamChunksAnthropicSingleSlice: given the anthropic v0.16.0
// shape (content_block_start emits one slice carrying id/name and the
// complete args; content_block_stop yields no chunk),
// When the slice merges and the stream finishes,
// Then the call assembles from that single slice and the fragment drops.
func TestMergeStreamChunksAnthropicSingleSlice(t *testing.T) {
	var full messages.Message
	// anthropic v0.16.0 shape: content_block_start emits one slice carrying
	// id/name and the complete args; content_block_stop yields no chunk at
	// all. The merge must assemble the call from that single slice.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.ToolCallChunkBlock{ID: "toolu_1", Name: "HostEcho", Args: `{"Text":"ping"}`, Index: 0},
	}})
	if len(full.ToolCalls) != 1 || full.ToolCalls[0].Name != "HostEcho" || full.ToolCalls[0].Args["Text"] != "ping" {
		t.Fatalf("ToolCalls = %+v, want the assembled call", full.ToolCalls)
	}
	FinishToolCallMerge(&full)
	if len(full.ContentBlocks) != 0 {
		t.Fatalf("ContentBlocks = %+v, want the fragment dropped", full.ContentBlocks)
	}
}

// TestMergeStreamChunksAssembledCallsStillMerge: given slices plus an
// assembled terminal call with the same ID (a provider/gateway that still
// emits both),
// When they merge,
// Then no duplicate results — same-ID calls merge.
func TestMergeStreamChunksAssembledCallsStillMerge(t *testing.T) {
	var full messages.Message
	// A provider or gateway that still emits an assembled terminal call
	// alongside (or instead of) the slices must not produce a duplicate:
	// same-ID calls merge.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.ToolCallChunkBlock{ID: "call_1", Name: "bash", Args: `{"command":"echo hi"}`, Index: 0},
	}})
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
		{ID: "call_1", Name: "bash", Args: map[string]any{"command": "echo hi"}},
	}})
	if len(full.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %+v, want the duplicate merged away", full.ToolCalls)
	}
}

// TestMergeStreamChunksUsageAccumulates: given anthropic usage split across
// events (message_start input tokens, message_delta output tokens — neither
// snapshot complete),
// When the chunks merge,
// Then the merge takes per-field maxima and re-derives the total.
func TestMergeStreamChunksUsageAccumulates(t *testing.T) {
	var full messages.Message
	// anthropic streams usage split across events: message_start carries
	// input tokens, message_delta the output tokens. Neither snapshot is
	// complete, so the merge takes per-field maxima and re-derives the total.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, UsageMetadata: messages.UsageMetadata{
		InputTokens: 10, TotalTokens: 10,
	}})
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, UsageMetadata: messages.UsageMetadata{
		OutputTokens: 5, TotalTokens: 5,
	}})
	um := full.UsageMetadata
	if um.InputTokens != 10 || um.OutputTokens != 5 || um.TotalTokens != 15 {
		t.Fatalf("usage = %+v, want in=10 out=5 total=15", um)
	}
}

// TestMergeStreamChunksDropsAnthropicToolUsePartials: given the anthropic
// raw stream (content_block_start and every input_json_delta yield
// NonStandard tool_use partials; content_block_stop yields the complete
// call in ToolCalls),
// When the chunks merge,
// Then the redundant partials are dropped — they replay as duplicate
// tool_use blocks on the wire — and only the complete call (and non-tool
// blocks) survive.
func TestMergeStreamChunksDropsAnthropicToolUsePartials(t *testing.T) {
	var full messages.Message
	// Anthropic raw stream: content_block_start and every input_json_delta
	// yield NonStandard tool_use partial blocks; content_block_stop yields the
	// complete call in ToolCalls. The partials are redundant for the merged
	// message and replay as duplicate tool_use blocks on the wire, so only
	// the complete call (and non-tool blocks) must survive the merge.
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.NonStandardContentBlock{Type: "tool_use", Value: map[string]any{
			"id": "tu_1", "name": "bash", "input": map[string]any{}, "index": 0,
		}},
		messages.ReasoningBlock{Reasoning: "thinking"},
	}})
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
		messages.NonStandardContentBlock{Type: "tool_use", Value: map[string]any{
			"input": `{"command":"ls`, "index": 0,
		}},
	}})
	MergeStreamChunks(&full, messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
		{ID: "tu_1", Name: "bash", Args: map[string]any{"command": "ls"}},
	}})
	if len(full.ContentBlocks) != 1 {
		t.Fatalf("ContentBlocks = %+v, want only the reasoning block", full.ContentBlocks)
	}
	if _, ok := full.ContentBlocks[0].(messages.ReasoningBlock); !ok {
		t.Fatalf("ContentBlocks[0] = %T, want ReasoningBlock preserved", full.ContentBlocks[0])
	}
	if len(full.ToolCalls) != 1 || full.ToolCalls[0].ID != "tu_1" {
		t.Fatalf("ToolCalls = %+v, want the complete call", full.ToolCalls)
	}
}

// Given a chunk carrying TextBlock and PlainTextBlock content,
// When TextDelta extracts,
// Then both blocks' text concatenates.
func TestTextDeltaFromContentBlocks(t *testing.T) {
	chunk := messages.Message{ContentBlocks: []messages.ContentBlock{
		messages.TextBlock{Text: "hi "},
		messages.PlainTextBlock{Text: "there"},
	}}
	if got := TextDelta(chunk); got != "hi there" {
		t.Fatalf("TextDelta = %q", got)
	}
}
