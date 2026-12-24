// Package sdk is the public, in-process Go SDK for the woca agent harness:
// one Query call assembles the same agent the CLI runs (model, tools, hooks,
// skills, MCP, permissions) and streams its progress as typed events.
//
// Interrupt resume-value convention: a custom OnInterrupt handler returns
// "y" or "n" for permission and plan_approval interrupts, and AskUserAnswer
// (one answer per question, in question order) for ask_user interrupts.
// The SDK keeps resume values thin and does not wrap these types further.

package engine

import (
	"encoding/json"
	"slices"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/cost"
)

// EventType classifies a streamed event.
type EventType string

const (
	EventAssistant EventType = "assistant"  // model message (text and/or tool calls)
	EventUser      EventType = "user"       // tool result message
	EventResult    EventType = "result"     // terminal envelope, always the last event (best-effort under cancellation: delivered whenever the events buffer has capacity)
	EventToolStart EventType = "tool_start" // tool invocation dispatched (Args set)
	EventToolEnd   EventType = "tool_end"   // tool finished (DurationMS) or was refused (Denied)
	EventCustom    EventType = "custom"     // host-emitted event (Custom set; see EventSink)
	EventInterrupt EventType = "interrupt"  // deferred-mode pause view (Interrupt set); the stream stays open until Resume

	EventModelDelta     EventType = "model_delta"     // streamed text increment (Delta set; WithStreamDeltas)
	EventReasoningDelta EventType = "reasoning_delta" // streamed thinking increment (Delta set; WithStreamDeltas)
)

// ToolEvent is the tool lifecycle observation (alias of the agent
// plane's type — one definition, both surfaces).
type ToolEvent = agent.ToolEvent

// ContentBlock is the public structured-content view of one assistant
// message block (text, thinking, or a tool call).
type ContentBlock struct {
	Type string `json:"type"` // "text" | "thinking" | "tool_use"
	Text string `json:"text,omitempty"`
}

// CustomEvent is a host-chosen event pushed onto the stream from inside
// a host tool (EventSinkFrom(ctx).Emit).
type CustomEvent struct {
	Type string          `json:"type"` // host-chosen, non-reserved
	Data json.RawMessage `json:"data"`
}

// ToolCall is one model-requested tool invocation.
type ToolCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// Message is an assistant or tool-result transcript message.
type Message struct {
	Role          string         `json:"role"`
	Content       string         `json:"content,omitempty"`
	ToolCallID    string         `json:"tool_call_id,omitempty"`
	ToolCalls     []ToolCall     `json:"tool_calls,omitempty"`
	ContentBlocks []ContentBlock `json:"content_blocks,omitempty"`
}

// Usage mirrors agent.UsageTotals (token accounting for the whole run).
type Usage struct {
	Requests         int `json:"requests"`
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	TotalTokens      int `json:"total_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

// Result is the terminal envelope of a run.
type Result struct {
	Subtype   string   `json:"subtype"` // success | error
	Text      string   `json:"result,omitempty"`
	Usage     Usage    `json:"usage"`
	CostUSD   *float64 `json:"total_cost_usd,omitempty"`
	NumTurns  int      `json:"num_turns,omitempty"`
	IsError   bool     `json:"is_error,omitempty"`
	ErrorText string   `json:"error,omitempty"`
}

// Event is one streamed item: exactly one of the payload fields is set,
// selected by Type (Message/Result for the transcript lane, Tool for the
// tool lifecycle lane, Custom for the host lane).
type Event struct {
	Type      EventType
	Message   *Message
	Result    *Result
	Tool      *ToolEvent
	Custom    *CustomEvent
	Interrupt *Interrupt // EventInterrupt only
	Delta     *Delta     // EventModelDelta / EventReasoningDelta only
}

// messageFrom converts an internal transcript message to the public shape.
// Role is normalized to the stream-json wire values ("assistant" / "user").
func messageFrom(m messages.Message) *Message {
	role := string(m.Role)
	switch m.Role {
	case messages.RoleAI:
		role = "assistant"
	case messages.RoleTool:
		role = "user"
	}
	msg := &Message{Role: role, Content: m.Content, ToolCallID: m.ToolCallID}
	for _, tc := range m.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Name, Args: tc.Args})
	}
	// Stream-aggregated messages may carry one block PER DELTA (plus
	// signature-carrier blocks with empty text): merge consecutive
	// same-type blocks into their whole-block view.
	for _, b := range m.ContentBlocks {
		var typ, text string
		switch blk := b.(type) {
		case messages.TextBlock:
			typ, text = "text", blk.Text
		case messages.ReasoningBlock:
			typ, text = "thinking", blk.Reasoning
		default:
			continue
		}
		if text == "" {
			continue
		}
		if n := len(msg.ContentBlocks); n > 0 && msg.ContentBlocks[n-1].Type == typ {
			msg.ContentBlocks[n-1].Text += text
			continue
		}
		msg.ContentBlocks = append(msg.ContentBlocks, ContentBlock{Type: typ, Text: text})
	}
	return msg
}

// resultEvent builds the terminal event from a finished run, mirroring
// sdkout.Writer.Final (usage, cost estimate, last AI text, error marking).
// ResultEvent assembles the terminal result envelope for a finished turn —
// the same construction Ask's streams end with. Exported for hosts that
// build custom output pipelines and want the identical wire shape.
func ResultEvent(transcript []messages.Message, u agent.UsageTotals, model string, numTurns int, runErr error) Event {
	r := &Result{Usage: Usage{
		Requests:         u.Requests,
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		TotalTokens:      u.TotalTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}, NumTurns: numTurns}
	if est, known := cost.Estimate(model, cost.Usage{
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
	}); known {
		r.CostUSD = &est
	}
	if runErr != nil {
		r.Subtype = "error"
		r.IsError = true
		r.ErrorText = runErr.Error()
	} else {
		r.Subtype = "success"
		r.Text = lastAIText(transcript)
	}
	return Event{Type: EventResult, Result: r}
}

// lastAIText returns the content of the last non-empty assistant message.
func lastAIText(transcript []messages.Message) string {
	for _, t := range slices.Backward(transcript) {
		if t.Role == messages.RoleAI && t.Content != "" {
			return t.Content
		}
	}
	return ""
}

// WireJSON serializes the event in the flattened stream-json shape,
// semantically compatible with sdkout's stream-json lines (same keys and
// values; key order may differ) — the format eval/woca_agent.py parses.
func (e Event) WireJSON() ([]byte, error) {
	wire := map[string]any{"type": string(e.Type)}
	if e.Message != nil {
		data, err := json.Marshal(e.Message)
		if err != nil {
			return nil, err
		}
		wire["message"] = json.RawMessage(data)
	}
	if t := e.Tool; t != nil {
		data, err := json.Marshal(t)
		if err != nil {
			return nil, err
		}
		wire["tool"] = json.RawMessage(data)
	}
	if c := e.Custom; c != nil {
		data, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		wire["custom"] = json.RawMessage(data)
	}
	if i := e.Interrupt; i != nil {
		data, err := json.Marshal(i)
		if err != nil {
			return nil, err
		}
		wire["interrupt"] = json.RawMessage(data)
	}
	if d := e.Delta; d != nil {
		data, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		wire["delta"] = json.RawMessage(data)
	}
	if i := e.Interrupt; i != nil {
		data, err := json.Marshal(i)
		if err != nil {
			return nil, err
		}
		wire["interrupt"] = json.RawMessage(data)
	}
	if d := e.Delta; d != nil {
		data, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		wire["delta"] = json.RawMessage(data)
	}
	if r := e.Result; r != nil {
		wire["subtype"] = r.Subtype
		if r.Text != "" {
			wire["result"] = r.Text
		}
		usage, err := json.Marshal(r.Usage)
		if err != nil {
			return nil, err
		}
		wire["usage"] = json.RawMessage(usage)
		if r.CostUSD != nil {
			wire["total_cost_usd"] = *r.CostUSD
		}
		if r.NumTurns != 0 {
			wire["num_turns"] = r.NumTurns
		}
		if r.IsError {
			wire["is_error"] = true
		}
		if r.ErrorText != "" {
			wire["error"] = r.ErrorText
		}
	}
	return json.Marshal(wire)
}
