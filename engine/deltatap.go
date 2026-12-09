// Token-delta streaming, route A (spec 2026-12-09 §4.2): a ModelWrapper
// tap at the ChatModel boundary — the position where every mainstream
// harness consumes reasoning deltas (OpenCode's protocol adapters, Codex's
// first-class reasoning events). The engine installs it with
// WithStreamDeltas(); the turn injects a ctx-scoped emitter, and the tap
// forwards each streamed chunk's incremental payload as Delta events.
//
// Two producer shapes are consumed (fork v0.16.1):
//   - Anthropic-family chunks: each thinking/text delta arrives as a
//     messages chunk whose ContentBlocks carries a ReasoningBlock (the
//     delta text) — the thinking lane; Content carries the text delta.
//   - Chat Completions chunks (WithReasoningContentKwargs, the deepseek
//     semantics): Content carries the text delta and
//     AdditionalKwargs["reasoning_content"] (OpenRouter spelling
//     "reasoning" as fallback) carries the reasoning delta slice.

package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"sync/atomic"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/runnables"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"
)

// BlockType classifies one delta.
type BlockType string

const (
	BlockText     BlockType = "text"
	BlockThinking BlockType = "thinking"
	BlockToolCall BlockType = "tool_call"
)

// Delta is one streamed increment (spec §4.2): refinement, not
// replacement — the full assistant message event still follows its
// deltas. RunID brackets one model call within the turn.
type Delta struct {
	Text      string    `json:"text"`
	BlockType BlockType `json:"block_type"`
	RunID     string    `json:"run_id"`
}

// deltaLane is one turn's delta lane: the stream-forwarding emitter plus
// the model-call ordinal (RunID) the tap draws per invocation.
type deltaLane struct {
	emit func(Delta)
	runs atomic.Int64
}

func (l *deltaLane) nextRun() string { return strconv.FormatInt(l.runs.Add(1), 10) }

type deltaLaneKey struct{}

// withDeltaLane is the engine's injection point (the turn ctx).
func withDeltaLane(ctx context.Context, lane *deltaLane) context.Context {
	return context.WithValue(ctx, deltaLaneKey{}, lane)
}

func deltaLaneFrom(ctx context.Context) *deltaLane {
	if lane, ok := ctx.Value(deltaLaneKey{}).(*deltaLane); ok {
		return lane
	}
	return nil
}

// deltaTapWrapper installs the tap as a ModelWrapper (innermost: closest
// to the provider, after any host wrappers). Idempotent: the agent
// re-applies its wrappers after every tool rebind, which would otherwise
// stack taps (and double every delta).
type deltaTapWrapper struct{}

func (deltaTapWrapper) WrapModel(m language.ChatModel) language.ChatModel {
	if _, ok := m.(deltaTap); ok {
		return m
	}
	return deltaTap{inner: m}
}

// deltaTap wraps one chat model, forwarding streamed increments through
// the ctx-scoped emitter. Without an emitter it is byte-identical
// pass-through.
type deltaTap struct {
	inner language.ChatModel
}

func (t deltaTap) Invoke(ctx context.Context, in []messages.Message, opts ...runnables.Option) (messages.Message, error) {
	reply, err := t.inner.Invoke(ctx, in, opts...)
	if err != nil {
		return reply, err
	}
	if lane := deltaLaneFrom(ctx); lane != nil {
		// Non-stream reasoning (CC kwargs semantics carry the full text):
		// one whole-block delta so the host sees the thinking lane even on
		// non-streaming invocations.
		if r := reasoningKwargs(reply.AdditionalKwargs); r != "" {
			lane.emit(Delta{Text: r, BlockType: BlockThinking, RunID: lane.nextRun()})
		}
	}
	return reply, nil
}

func (t deltaTap) Batch(ctx context.Context, ins [][]messages.Message, opts ...runnables.Option) ([]messages.Message, error) {
	return t.inner.Batch(ctx, ins, opts...)
}

func (t deltaTap) Capabilities() language.ChatModelCapabilities { return t.inner.Capabilities() }

func (t deltaTap) InputSchema() schema.Schema  { return t.inner.InputSchema() }
func (t deltaTap) OutputSchema() schema.Schema { return t.inner.OutputSchema() }

func (t deltaTap) BindTools(bound []coretools.Tool) (language.ChatModel, error) {
	// BindTools returns a bare bound copy; re-wrap so the tap survives
	// tool rebinds.
	b, err := t.inner.BindTools(bound)
	if err != nil {
		return nil, err
	}
	return deltaTap{inner: b}, nil
}

func (t deltaTap) Stream(ctx context.Context, in []messages.Message, opts ...runnables.Option) (runnables.Stream[messages.Message], error) {
	st, err := t.inner.Stream(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	lane := deltaLaneFrom(ctx)
	if lane == nil {
		return st, nil
	}
	return &tappedStream{inner: st, emit: lane.emit, runID: lane.nextRun()}, nil
}

// tappedStream walks the provider's chunk stream, extracting every
// incremental payload before passing the chunk through.
type tappedStream struct {
	inner runnables.Stream[messages.Message]
	emit  func(Delta)
	runID string
}

func (s *tappedStream) Next(ctx context.Context) (messages.Message, bool, error) {
	chunk, ok, err := s.inner.Next(ctx)
	if err != nil || !ok {
		return chunk, ok, err
	}
	s.forward(chunk)
	return chunk, true, nil
}

func (s *tappedStream) Close() error { return s.inner.Close() }

// forward extracts one chunk's increments: the reasoning lane first
// (blocks, then kwargs), then the text lane, then partial tool calls.
func (s *tappedStream) forward(chunk messages.Message) {
	for _, b := range chunk.ContentBlocks {
		switch blk := b.(type) {
		case messages.ReasoningBlock:
			if blk.Reasoning != "" {
				s.emit(Delta{Text: blk.Reasoning, BlockType: BlockThinking, RunID: s.runID})
			}
		case messages.TextBlock:
			if blk.Text != "" {
				s.emit(Delta{Text: blk.Text, BlockType: BlockText, RunID: s.runID})
			}
		}
	}
	if r := reasoningKwargs(chunk.AdditionalKwargs); r != "" {
		s.emit(Delta{Text: r, BlockType: BlockThinking, RunID: s.runID})
	}
	if chunk.Content != "" {
		s.emit(Delta{Text: chunk.Content, BlockType: BlockText, RunID: s.runID})
	}
	for _, tc := range chunk.ToolCalls {
		args, _ := json.Marshal(tc.Args)
		text := tc.Name
		if len(args) > 0 && string(args) != "null" {
			text += " " + string(args)
		}
		s.emit(Delta{Text: text, BlockType: BlockToolCall, RunID: s.runID})
	}
}

// reasoningKwargs reads the CC reasoning delta slice (deepseek
// "reasoning_content", OpenRouter "reasoning").
func reasoningKwargs(kwargs map[string]any) string {
	if kwargs == nil {
		return ""
	}
	for _, key := range []string{"reasoning_content", "reasoning"} {
		if s, ok := kwargs[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
