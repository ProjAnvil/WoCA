package agent

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/model"
)

// TextDelta extracts the incremental text from a streaming chunk. Providers
// deliver text either as chunk.Content or as text/text_delta content blocks.
func TextDelta(chunk messages.Message) string {
	if chunk.Content != "" {
		return chunk.Content
	}
	var b strings.Builder
	for _, block := range chunk.ContentBlocks {
		switch v := block.(type) {
		case messages.TextBlock:
			b.WriteString(v.Text)
		case messages.PlainTextBlock:
			b.WriteString(v.Text)
		}
	}
	return b.String()
}

// ReasoningDeltaText extracts the incremental chain-of-thought text from a
// streaming chunk (Anthropic thinking deltas, DeepSeek/GLM
// reasoning_content), leaving the answer text to TextDelta.
func ReasoningDeltaText(chunk messages.Message) string {
	var b strings.Builder
	for _, block := range chunk.ContentBlocks {
		if rb, ok := block.(messages.ReasoningBlock); ok {
			b.WriteString(rb.Reasoning)
		}
	}
	return b.String()
}

// MergeStreamChunks accumulates a streaming chunk into full. The first chunk
// seeds role/ID/metadata; later chunks append text and merge tool calls by ID.
//
// langchain v0.16.0 streaming is slice-only: providers emit incremental
// ToolCallChunkBlock slices and never re-emit assembled calls, so the merge
// derives ToolCalls from the slices itself. The accumulating fragments stay
// in full.ContentBlocks (same-Index slices concatenate their args strings)
// and ToolCalls is rebuilt from them on every merge, so mid-stream callers
// (speculative dispatch) see each call as soon as its accumulated args parse.
// A call whose args have not parsed yet keeps a nil Args map. While the
// stream is in flight the fragment blocks are the accumulator; call
// FinishToolCallMerge once the stream ends to drop them from the finished
// message (they would pollute the persisted history, the token estimate, and
// cross-provider replay). anthropic NonStandard tool_use partials
// (pre-v0.16 shapes) are dropped outright: the slices carry the same
// information.
//
// streamMessage runs one model call over the streaming transport — the one
// the conversation itself rides — and returns the merged reply. The side
// calls of the harness (summaries, the goal assessment) go through it too:
// a non-streaming call is a second path on every provider and gateway, and
// one that only answers once it is complete.
func streamMessage(ctx context.Context, m language.ChatModel, input []messages.Message) (messages.Message, error) {
	stream, err := m.Stream(ctx, input)
	if err != nil {
		return messages.Message{}, err
	}
	defer func() { _ = stream.Close() }()
	var full messages.Message
	for {
		chunk, ok, err := stream.Next(ctx)
		if err != nil {
			return messages.Message{}, err
		}
		if !ok {
			if full.Role == "" {
				full = messages.AI("")
			}
			FinishToolCallMerge(&full)
			return full, nil
		}
		if model.IsRestartChunk(chunk) {
			full = messages.Message{} // the failed attempt's partial reply is discarded
			continue
		}
		MergeStreamChunks(&full, chunk)
	}
}

func MergeStreamChunks(full *messages.Message, chunk messages.Message) {
	if full.Role == "" {
		// Seed only the message skeleton; the payload below merges through
		// the same paths for every chunk, first one included.
		full.Role = chunk.Role
		full.Name = chunk.Name
		full.ID = chunk.ID
	}
	full.Content += TextDelta(chunk)
	full.ContentBlocks = append(full.ContentBlocks, dropNonStandardToolUse(chunk.ContentBlocks)...)
	mergeToolCallSlices(full)
	for _, tc := range chunk.ToolCalls {
		mergeToolCall(&full.ToolCalls, tc)
	}
	full.UsageMetadata = mergeUsage(full.UsageMetadata, chunk.UsageMetadata)
	if chunk.ResponseMetadata != nil {
		full.ResponseMetadata = chunk.ResponseMetadata
	}
	mergeReasoningKwargs(full, &chunk)
}

// mergeReasoningKwargs concatenates the streamed reasoning delta slices
// (Chat Completions gateways carry them in additional_kwargs —
// "reasoning_content" deepseek-style, "reasoning" OpenRouter-style) into
// the full message's kwargs, mirroring the stream-end aggregate. Without
// this, replaying a reasoning model's tool round loses the thinking the
// endpoint requires back.
func mergeReasoningKwargs(full, chunk *messages.Message) {
	if len(chunk.AdditionalKwargs) == 0 {
		return
	}
	for _, key := range []string{"reasoning_content", "reasoning"} {
		delta, ok := chunk.AdditionalKwargs[key].(string)
		if !ok || delta == "" {
			continue
		}
		if full.AdditionalKwargs == nil {
			full.AdditionalKwargs = map[string]any{}
		}
		prev, _ := full.AdditionalKwargs[key].(string)
		full.AdditionalKwargs[key] = prev + delta
	}
}

// FinishToolCallMerge strips the accumulating ToolCallChunkBlock fragments
// from a finished stream merge. After this the message no longer carries
// slice state; merging more chunks into it re-accumulates from scratch.
func FinishToolCallMerge(full *messages.Message) {
	full.ContentBlocks = dropToolCallFragments(full.ContentBlocks)
}

// mergeToolCallSlices folds the ToolCallChunkBlock fragments in
// full.ContentBlocks into full.ToolCalls: fragments sharing an Index are one
// call (the Index is the provider's own call ordinal — openai's
// tool_calls array position, anthropic's content-block index — so it is
// stable across the slices of one call), each merge re-parses the
// concatenated args, and calls keep their ID/Name/Args once any slice sets
// them.
func mergeToolCallSlices(full *messages.Message) {
	var blocks []messages.ToolCallChunkBlock
	for _, block := range full.ContentBlocks {
		if tcb, ok := block.(messages.ToolCallChunkBlock); ok {
			blocks = append(blocks, tcb)
		}
	}
	if len(blocks) == 0 {
		return
	}
	calls := full.ToolCalls
	// Place (and grow) by Index so call identity survives chunks that only
	// carry fragments; a slice without an Index falls back to its position
	// in the accumulated block sequence.
	for seq, tcb := range blocks {
		idx := sliceIndex(tcb.Index, seq)
		for len(calls) <= idx {
			calls = append(calls, messages.ToolCall{})
		}
		c := &calls[idx]
		if tcb.ID != "" {
			c.ID = tcb.ID
		}
		if tcb.Name != "" {
			c.Name = tcb.Name
		}
	}
	// Concatenate the args per Index and parse; a parse failure keeps Args
	// nil until a later slice completes the JSON.
	raw := make(map[int]string, len(blocks))
	for seq, tcb := range blocks {
		raw[sliceIndex(tcb.Index, seq)] += tcb.Args
	}
	for idx, s := range raw {
		if args, ok := parseJSONArgs(s); ok {
			calls[idx].Args = args
		}
	}
	full.ToolCalls = calls
}

// sliceIndex normalizes a ToolCallChunkBlock Index (any: JSON numbers decode
// as float64, in-process emitters use int) to the call ordinal; seq is the
// fallback position for a missing Index.
func sliceIndex(v any, seq int) int {
	switch n := v.(type) {
	case nil:
		return seq
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return seq
}

// parseJSONArgs parses accumulated slice args; false means the JSON is still
// incomplete (or invalid) and the call keeps its previous parse.
func parseJSONArgs(raw string) (map[string]any, bool) {
	if raw == "" {
		return nil, false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, false
	}
	return args, true
}

// dropNonStandardToolUse removes pre-v0.16 anthropic tool_use partials,
// leaving ToolCallChunkBlock slices (the v0.16 accumulator) untouched.
func dropNonStandardToolUse(blocks []messages.ContentBlock) []messages.ContentBlock {
	out := blocks
	dropped := false
	for i, block := range blocks {
		if ns, ok := block.(messages.NonStandardContentBlock); ok && ns.Type == "tool_use" {
			if !dropped {
				out = slices.Clone(blocks[:i])
				dropped = true
			}
			continue
		}
		if dropped {
			out = append(out, block)
		}
	}
	return out
}

// mergeUsage merges two stream usage snapshots. anthropic splits usage
// across events (message_start carries input tokens, message_delta the
// output tokens) and openai replays snapshots, so per-field maxima are
// correct for both; the total is re-derived since neither snapshot may see
// both sides.
func mergeUsage(a, b messages.UsageMetadata) messages.UsageMetadata {
	if b.TotalTokens == 0 && b.InputTokens == 0 && b.OutputTokens == 0 && b.InputTokenDetails == nil {
		return a
	}
	if a.TotalTokens == 0 && a.InputTokens == 0 && a.OutputTokens == 0 && a.InputTokenDetails == nil {
		return b
	}
	merged := messages.UsageMetadata{
		InputTokens:  max(a.InputTokens, b.InputTokens),
		OutputTokens: max(a.OutputTokens, b.OutputTokens),
	}
	merged.TotalTokens = max(max(a.TotalTokens, b.TotalTokens), merged.InputTokens+merged.OutputTokens)
	merged.InputTokenDetails = mergeInputDetails(a.InputTokenDetails, b.InputTokenDetails)
	merged.OutputTokenDetails = mergeOutputDetails(a.OutputTokenDetails, b.OutputTokenDetails)
	return merged
}

func mergeInputDetails(a, b *messages.InputTokenDetails) *messages.InputTokenDetails {
	if a == nil && b == nil {
		return nil
	}
	merged := &messages.InputTokenDetails{}
	if a != nil {
		*merged = *a
	}
	if b != nil {
		merged.CacheRead = max(merged.CacheRead, b.CacheRead)
		merged.CacheCreation = max(merged.CacheCreation, b.CacheCreation)
		merged.Audio = max(merged.Audio, b.Audio)
		merged.Ephemeral5mInputTokens = max(merged.Ephemeral5mInputTokens, b.Ephemeral5mInputTokens)
		merged.Ephemeral1hInputTokens = max(merged.Ephemeral1hInputTokens, b.Ephemeral1hInputTokens)
	}
	return merged
}

func mergeOutputDetails(a, b *messages.OutputTokenDetails) *messages.OutputTokenDetails {
	if a == nil && b == nil {
		return nil
	}
	merged := &messages.OutputTokenDetails{}
	if a != nil {
		*merged = *a
	}
	if b != nil {
		merged.Reasoning = max(merged.Reasoning, b.Reasoning)
		merged.Audio = max(merged.Audio, b.Audio)
	}
	return merged
}

// dropToolCallFragments returns blocks without tool-call stream fragments:
// anthropic NonStandard tool_use partials (pre-v0.16 shapes; the complete
// call arrives in ToolCalls at content_block_stop). ToolCallChunkBlock
// slices are handled by mergeToolCallSlices, not dropped here.
// The slice is returned unchanged (no copy) when nothing is dropped.
func dropToolCallFragments(blocks []messages.ContentBlock) []messages.ContentBlock {
	out := blocks
	dropped := false
	for i, block := range blocks {
		if isToolCallFragment(block) {
			if !dropped {
				out = slices.Clone(blocks[:i])
				dropped = true
			}
			continue
		}
		if dropped {
			out = append(out, block)
		}
	}
	return out
}

func isToolCallFragment(block messages.ContentBlock) bool {
	switch v := block.(type) {
	case messages.ToolCallChunkBlock:
		return true
	case messages.NonStandardContentBlock:
		// tool_use partials only: other NonStandard blocks (e.g. woca's own
		// restart markers) must survive the merge.
		return v.Type == "tool_use"
	}
	return false
}

// mergeToolCall merges a tool call into calls, matching by ID (or appending).
func mergeToolCall(calls *[]messages.ToolCall, tc messages.ToolCall) {
	if tc.ID != "" {
		for i := range *calls {
			if (*calls)[i].ID == tc.ID {
				if (*calls)[i].Name == "" {
					(*calls)[i].Name = tc.Name
				}
				if (*calls)[i].Args == nil {
					(*calls)[i].Args = map[string]any{}
				}
				maps.Copy((*calls)[i].Args, tc.Args)
				return
			}
		}
	}
	*calls = append(*calls, tc)
}
