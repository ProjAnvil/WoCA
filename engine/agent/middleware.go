// middleware.go drives the fork's agent-middleware vocabulary
// (langchain/agents/middleware types, agents.*Hook interfaces) inside the
// woca graph's own nodes. woca is a custom loop, not create_react_agent, so
// the stack has no fork executor to lean on: this file IS the executor. The
// semantics it mirrors — handler nesting, result normalization, command
// accumulation — are the fork's (create_agent.go's model node and the
// slices.Backward wrap loops), cited per site.

package agent

import (
	"context"
	"fmt"
	"slices"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/langchain-golang/langchain/agents"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"
)

// wocaStateKeys are the woca graph's own channels: middleware state
// contributions with these names are dropped (the woca key wins, mirroring
// the fork's caller-wins rule for state-field conflicts,
// agents/state_schema.go), because the woca reducers own their semantics.
var wocaStateKeys = map[string]bool{
	"messages":           true,
	decisionsChannelName: true,
	childErrorChannel:    true,
	subagentChannelName:  true,
}

// middlewareOf returns the configured middlewares implementing at least one
// woca-supported hook. WrapModelStreamHook middlewares ride the stack so the
// model node's streaming loop can compose their delta transform
// (streamDeltaTransform below).
func middlewareOf(all []any) []any {
	out := make([]any, 0, len(all))
	for _, mw := range all {
		switch mw.(type) {
		case agents.WrapModelCallHook, agents.WrapModelCallResultHook, agents.WrapToolCallHook,
			middleware.StateSchemaContributor, middleware.ToolProvider, middleware.WrapModelStreamHook:
			out = append(out, mw)
		}
	}
	return out
}

// streamDeltaTransform composes the WrapModelStreamHook middlewares into the
// single DeltaTransform the model node's streaming loop applies to each text
// delta and to the assembled reply text. Mirrors the fork's model node
// (langchain/agents/create_agent.go:3355-3375): composition starts from an
// identity seed and folds BACKWARD over the middleware list, so the
// FIRST-registered middleware ends up outermost — its TransformModelStream
// receives the transform composed from everyone else and returns the closure
// that wraps them, ordering identically to WrapModelCall/WrapToolCall
// nesting. nil when no middleware implements the hook: the streaming loop's
// zero-overhead gate (no transform call, byte-identical emission).
//
// Compose per model call, not once at assembly: stateful transforms (PII
// lookback buffering, middleware/pii.go's per-call piiStreamState) must start
// every call with fresh state, exactly as the fork composes inside
// invokeModelStreaming before any delta flows.
func (a *Agent) streamDeltaTransform() middleware.DeltaTransform {
	found := false
	transform := middleware.DeltaTransform(func(text string) string { return text })
	for _, mw := range slices.Backward(a.middlewares) {
		if hook, ok := mw.(middleware.WrapModelStreamHook); ok {
			transform = hook.TransformModelStream(transform)
			found = true
		}
	}
	if !found {
		return nil
	}
	return transform
}

// applyDeltaTransform rewrites the assembled reply's text through the
// composed delta transform — both Content and any text content blocks —
// mirroring the fork's applyDeltaTransform
// (langchain/agents/create_agent.go:3460-3478): the assembled message the
// model call returns (into state, the wrap chain, and downstream hooks)
// stays consistent with the transformed deltas. Non-text blocks (tool-call
// fragments, reasoning) are untouched, and re-running a per-delta transform
// on the assembled text is intentional — the redaction use case is
// idempotent, and it keeps final text == concat(transformed deltas).
func applyDeltaTransform(msg messages.Message, transform middleware.DeltaTransform) messages.Message {
	if msg.Content != "" {
		msg.Content = transform(msg.Content)
	}
	for i, block := range msg.ContentBlocks {
		switch b := block.(type) {
		case messages.TextBlock:
			if b.Text != "" {
				b.Text = transform(b.Text)
				msg.ContentBlocks[i] = b
			}
		case messages.PlainTextBlock:
			if b.Text != "" {
				b.Text = transform(b.Text)
				msg.ContentBlocks[i] = b
			}
		}
	}
	return msg
}

// middlewareTools returns the tools ToolProvider middlewares contribute,
// merged ahead of the caller's ExtraTools (fork ordering:
// create_agent.go's mergeMiddlewareTools).
func (a *Agent) middlewareTools() []coretools.Tool {
	var out []coretools.Tool
	for _, mw := range a.middlewares {
		if p, ok := mw.(middleware.ToolProvider); ok {
			out = append(out, p.ProvidedTools()...)
		}
	}
	return out
}

// middlewareStateFields returns the state fields StateSchemaContributor
// middlewares declare, skipping woca-owned keys. Registered at graph build
// BEFORE the woca channels, so the woca registration wins a conflict —
// which is also why the woca-key skip above is belt and braces.
func (a *Agent) middlewareStateFields() []middleware.StateField {
	var out []middleware.StateField
	for _, mw := range a.middlewares {
		if c, ok := mw.(middleware.StateSchemaContributor); ok {
			for _, f := range c.StateSchema() {
				if wocaStateKeys[f.Name] {
					continue
				}
				out = append(out, f)
			}
		}
	}
	return out
}

// liftSystemPrompt splits the conversation woca feeds the model into the
// middleware view: the leading assembled system message (woca keeps the
// system prompt as msgs[0]) moves into ModelRequest.SystemPrompt, and
// Messages carries the rest. Middleware rewrites of SystemPrompt /
// SystemMessage are re-assembled by the inner handler.
func liftSystemPrompt(msgs []messages.Message) (system string, rest []messages.Message) {
	if len(msgs) > 0 && msgs[0].Role == messages.RoleSystem {
		return msgs[0].Content, msgs[1:]
	}
	return "", msgs
}

// modelCallOutcome is the chain's outcome: the normalized response plus the
// commands every wrap layer returned, accumulated inner-first (the fork's
// NormalizeModelCallResult contract — each ExtendedModelResponse layer
// contributes its command; none is dropped).
type modelCallOutcome struct {
	resp     middleware.ModelResponse
	commands []*middleware.Command
}

// runModelMiddleware executes the model call through the WrapModelCall
// chain. call is the woca model path (the existing streaming loop — the
// chain wraps, it does not replace). With no model middleware it runs call
// directly: zero overhead, byte-identical behavior. The returned update map
// carries "messages" plus any command state writes; merge it into the model
// node's return.
func (a *Agent) runModelMiddleware(ctx context.Context, state map[string]any, msgs []messages.Message, call func(ctx context.Context, msgs []messages.Message) (messages.Message, error)) (map[string]any, error) {
	system, rest := liftSystemPrompt(msgs)
	tools := make([]any, 0, len(a.toolList))
	a.mu.Lock()
	bound := a.boundModel
	toolList := slices.Clone(a.toolList)
	a.mu.Unlock()
	for _, t := range toolList {
		tools = append(tools, t)
	}
	req, err := middleware.NewModelRequest(middleware.ModelRequest{
		Model:        bound,
		Messages:     rest,
		SystemPrompt: system,
		Tools:        tools,
		State:        state,
	})
	if err != nil {
		return nil, err
	}
	// The innermost handler re-assembles the middleware view into the
	// conversation shape woca's model path expects (system message back at
	// the head) and runs the real call.
	inner := func(c context.Context, r middleware.ModelRequest) (modelCallOutcome, error) {
		callMsgs := append([]messages.Message(nil), r.Messages...)
		if r.SystemMessage != nil {
			callMsgs = append([]messages.Message{*r.SystemMessage}, callMsgs...)
		} else if r.SystemPrompt != "" {
			callMsgs = append([]messages.Message{messages.System(r.SystemPrompt)}, callMsgs...)
		}
		full, err := call(c, callMsgs)
		if err != nil {
			return modelCallOutcome{}, err
		}
		return modelCallOutcome{resp: middleware.ModelResponse{Result: []messages.Message{full}}}, nil
	}
	// Nest outermost-first: registration order [A, B] means A receives the
	// request first (A wraps B wraps the call). Backward iteration builds
	// exactly that — the fork's own wrap loops (create_agent.go's model and
	// tool nodes) compose the same way. A middleware implementing both hook
	// shapes runs only the Result variant (fork precedence rule).
	handler := inner
	for _, mw := range slices.Backward(a.middlewares) {
		if h, ok := mw.(agents.WrapModelCallResultHook); ok {
			in := handler
			handler = func(c context.Context, r middleware.ModelRequest) (modelCallOutcome, error) {
				// The inner handler runs only if this layer calls it — a
				// short-circuiting middleware must not execute the model
				// call (and the inner commands stay empty exactly then).
				var innerOut modelCallOutcome
				res, err := h.WrapModelCallResult(c, r, func(c context.Context, r middleware.ModelRequest) (middleware.ModelResponse, error) {
					out, err := in(c, r)
					if err != nil {
						return middleware.ModelResponse{}, err
					}
					innerOut = out
					return out.resp, nil
				})
				if err != nil {
					return modelCallOutcome{}, err
				}
				normalized, cmd, err := middleware.NormalizeModelCallResult(res)
				if err != nil {
					return modelCallOutcome{}, err
				}
				out := modelCallOutcome{resp: normalized, commands: innerOut.commands}
				if cmd != nil {
					out.commands = append(out.commands, cmd)
				}
				return out, nil
			}
			continue
		}
		if h, ok := mw.(agents.WrapModelCallHook); ok {
			in := handler
			handler = func(c context.Context, r middleware.ModelRequest) (modelCallOutcome, error) {
				var innerOut modelCallOutcome
				resp, err := h.WrapModelCall(c, r, func(c context.Context, r middleware.ModelRequest) (middleware.ModelResponse, error) {
					out, err := in(c, r)
					if err != nil {
						return middleware.ModelResponse{}, err
					}
					innerOut = out
					return out.resp, nil
				})
				if err != nil {
					return modelCallOutcome{}, err
				}
				return modelCallOutcome{resp: resp, commands: innerOut.commands}, nil
			}
		}
	}
	outcome, err := handler(ctx, req)
	if err != nil {
		return nil, err
	}
	if len(outcome.resp.Result) == 0 {
		return nil, fmt.Errorf("agent: middleware returned an empty model response")
	}
	update := map[string]any{"messages": outcome.resp.Result}
	for _, cmd := range outcome.commands {
		if err := applyMiddlewareCommand(update, cmd); err != nil {
			return nil, err
		}
	}
	return update, nil
}

// applyMiddlewareCommand merges a middleware Command's Update into a node
// update. "messages" appends (both batches reach the graph reducer — the
// fork's accumulation semantics); woca-unsupported create_agent state keys
// fail the run rather than silently dropping (jump_to/structured_response
// have no consumer in the woca graph); anything else rides its channel —
// declared contributors through their registered reducer, unknown keys
// through langgraph's implicit LastValue.
func applyMiddlewareCommand(update map[string]any, cmd *middleware.Command) error {
	if cmd == nil {
		return nil
	}
	if err := cmd.ValidateForWrapModelCall(); err != nil {
		return fmt.Errorf("agent: middleware command: %w", err)
	}
	for k, v := range cmd.Update {
		switch k {
		case "jump_to", "structured_response":
			return fmt.Errorf("agent: middleware command key %q is not supported by the woca graph", k)
		case "messages":
			extra, ok := v.([]messages.Message)
			if !ok {
				return fmt.Errorf("agent: middleware command messages must be []messages.Message, got %T", v)
			}
			cur, ok := update["messages"].([]messages.Message)
			if !ok {
				return fmt.Errorf("agent: middleware command merged into a non-messages update")
			}
			update["messages"] = append(cur, extra...)
		default:
			update[k] = v
		}
	}
	return nil
}

// runToolMiddleware executes one tool call through the WrapToolCall chain.
// The permission chain has already run (decisions committed in state): wrap
// wraps pure execution, guard decides whether it runs — orthogonal layers.
// With no tool middleware it runs exec directly. The returned message is
// the tool result the conversation carries.
func (a *Agent) runToolMiddleware(ctx context.Context, state map[string]any, call messages.ToolCall, exec func(ctx context.Context, name string, args map[string]any) messages.Message) (messages.Message, error) {
	a.mu.Lock()
	tool := a.toolByName[call.Name]
	a.mu.Unlock()
	inner := func(c context.Context, r middleware.ToolCallRequest) (messages.Message, error) {
		// WithTool redirections replace the implementation; a plain call
		// still routes through the name-based path so the bash policy and
		// unknown-tool handling keep applying.
		if r.Tool != nil && r.Tool.Name() != r.ToolCall.Name {
			res, err := r.Tool.Invoke(c, r.ToolCall.Args)
			if err != nil {
				return messages.Tool(r.ToolCall.ID, fmt.Sprintf("Error: %v", err)), nil
			}
			return messages.Tool(r.ToolCall.ID, res.Content), nil
		}
		return exec(c, r.ToolCall.Name, r.ToolCall.Args), nil
	}
	handler := inner
	for _, mw := range slices.Backward(a.middlewares) {
		if h, ok := mw.(agents.WrapToolCallHook); ok {
			in := handler
			handler = func(c context.Context, r middleware.ToolCallRequest) (messages.Message, error) {
				return h.WrapToolCall(c, r, in)
			}
		}
	}
	return handler(ctx, middleware.ToolCallRequest{
		ToolCall: middleware.ToolCall{Name: call.Name, Args: call.Args, ID: call.ID},
		Tool:     tool,
		State:    state,
	})
}

// hasModelMiddleware reports whether any configured middleware implements
// the model wrap hooks (the model node uses this to pick its path).
func (a *Agent) hasModelMiddleware() bool {
	for _, mw := range a.middlewares {
		switch mw.(type) {
		case agents.WrapModelCallHook, agents.WrapModelCallResultHook:
			return true
		}
	}
	return false
}

// hasToolMiddleware reports whether any configured middleware implements
// the tool wrap hook (the tools node uses this to pick its path).
func (a *Agent) hasToolMiddleware() bool {
	for _, mw := range a.middlewares {
		if _, ok := mw.(agents.WrapToolCallHook); ok {
			return true
		}
	}
	return false
}
