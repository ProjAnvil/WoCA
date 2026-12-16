// Thinking-fragment merge: providers emit one ReasoningBlock per
// thinking_delta plus empty signature carriers; the merged message must
// carry one complete block per wire index (concatenated text, assembled
// signature) — fragment blocks would serialize as a broken multi-thinking
// chain on replay.
package agent

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

func TestMergeStreamChunksReasoningFragments(t *testing.T) {
	var full messages.Message
	chunks := []messages.Message{
		{Role: messages.RoleAI, ContentBlocks: []messages.ContentBlock{
			messages.ReasoningBlock{Index: 0, Reasoning: "Think "},
		}},
		{ContentBlocks: []messages.ContentBlock{
			// JSON-decoded indexes arrive as float64.
			messages.ReasoningBlock{Index: float64(0), Reasoning: "more, "},
		}},
		{ContentBlocks: []messages.ContentBlock{
			messages.ReasoningBlock{Index: 0, Reasoning: "then conclude."},
		}},
		{ContentBlocks: []messages.ContentBlock{
			// signature_delta carriers: empty text, signature slices.
			messages.ReasoningBlock{Index: 0, Extras: map[string]any{"signature": "sig-A"}},
		}},
		{ContentBlocks: []messages.ContentBlock{
			messages.ReasoningBlock{Index: 0, Extras: map[string]any{"signature": "sig-B"}},
		}},
	}
	for _, chunk := range chunks {
		MergeStreamChunks(&full, chunk)
	}

	var reasoning []messages.ReasoningBlock
	for _, block := range full.ContentBlocks {
		if rb, ok := block.(messages.ReasoningBlock); ok {
			reasoning = append(reasoning, rb)
		}
	}
	if len(reasoning) != 1 {
		t.Fatalf("merged message carries %d ReasoningBlocks, want 1: %+v", len(reasoning), reasoning)
	}
	if want := "Think more, then conclude."; reasoning[0].Reasoning != want {
		t.Fatalf("Reasoning = %q, want %q", reasoning[0].Reasoning, want)
	}
	if got, _ := reasoning[0].Extras["signature"].(string); got != "sig-Asig-B" {
		t.Fatalf("signature = %q, want %q (slices concatenate)", got, "sig-Asig-B")
	}

	// The finished-message cleanup drops tool fragments only: the merged
	// thinking block survives.
	FinishToolCallMerge(&full)
	for _, block := range full.ContentBlocks {
		if rb, ok := block.(messages.ReasoningBlock); ok && rb.Reasoning != "Think more, then conclude." {
			t.Fatalf("thinking block lost in FinishToolCallMerge: %+v", rb)
		}
	}
}

func TestMergeStreamChunksReasoningDistinctIndexes(t *testing.T) {
	var full messages.Message
	chunks := []messages.Message{
		{ContentBlocks: []messages.ContentBlock{
			messages.ReasoningBlock{Index: 0, Reasoning: "first "},
			messages.TextBlock{Index: 1, Text: "answer text"},
		}},
		{ContentBlocks: []messages.ContentBlock{
			messages.ToolCallChunkBlock{Index: 2, ID: "t1", Name: "Echo"},
		}},
		{ContentBlocks: []messages.ContentBlock{
			messages.ReasoningBlock{Index: 0, Reasoning: "block"},
			messages.ReasoningBlock{Index: 2, Reasoning: "stray"},
		}},
	}
	for _, chunk := range chunks {
		MergeStreamChunks(&full, chunk)
	}

	var reasoning0, reasoning2, textSeen int
	for _, block := range full.ContentBlocks {
		switch v := block.(type) {
		case messages.ReasoningBlock:
			switch reasoningIndexKey(v.Index) {
			case "0":
				reasoning0++
			case "2":
				reasoning2++
			}
		case messages.TextBlock:
			textSeen++
		}
	}
	if reasoning0 != 1 || reasoning2 != 1 {
		t.Fatalf("per-index accumulated blocks = %d/%d, want 1/1", reasoning0, reasoning2)
	}
	if textSeen != 1 {
		t.Fatalf("text blocks = %d, want 1 (untouched by the reasoning merge)", textSeen)
	}
	// The tool fragment still feeds the tool-call accumulator. Its index is
	// the wire content-block ordinal (thinking=0, text=1, tool=2), so
	// mid-stream the call sits at position 2 behind placeholder slots.
	if len(full.ToolCalls) != 3 || full.ToolCalls[2].Name != "Echo" || full.ToolCalls[2].ID != "t1" {
		t.Fatalf("ToolCalls = %+v, want placeholders then Echo at ordinal position", full.ToolCalls)
	}
	// Finishing the stream compacts the placeholders away.
	FinishToolCallMerge(&full)
	if len(full.ToolCalls) != 1 || full.ToolCalls[0].Name != "Echo" || full.ToolCalls[0].ID != "t1" {
		t.Fatalf("ToolCalls after finish = %+v, want the compacted Echo call", full.ToolCalls)
	}
}
