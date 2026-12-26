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
	"iter"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/langchain-golang/langchain/agents"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/woca/engine/model"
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
// (streamDeltaTransform below); BeforeAgentHook/AfterAgentHook/
// AfterAgentUpdateHook middlewares ride it so the run lifecycle can fire
// them once per invocation (applyBeforeAgent/finishRunHooks below).
func middlewareOf(all []any) []any {
	out := make([]any, 0, len(all))
	for _, mw := range all {
		switch mw.(type) {
		case agents.WrapModelCallHook, agents.WrapModelCallResultHook, agents.WrapToolCallHook,
			middleware.StateSchemaContributor, middleware.ToolProvider, middleware.WrapModelStreamHook,
			agents.BeforeAgentHook, agents.AfterAgentHook, agents.AfterAgentUpdateHook:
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
// chain wraps, it does not replace); it receives the model the request
// resolved to, so Model/Tools rewrites reach the real call. With no model
// middleware the node runs call directly: zero overhead, byte-identical
// behavior. The returned update map carries "messages" plus any command
// state writes; merge it into the model node's return.
func (a *Agent) runModelMiddleware(ctx context.Context, state map[string]any, msgs []messages.Message, call func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error)) (map[string]any, error) {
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
	// the head), re-prepares the call from the request (prepareModelCall —
	// Model and Tools rewrites take effect per call) and runs the real call.
	inner := func(c context.Context, r middleware.ModelRequest) (modelCallOutcome, error) {
		callModel, err := a.prepareModelCall(r, bound, toolList)
		if err != nil {
			return modelCallOutcome{}, err
		}
		callMsgs := append([]messages.Message(nil), r.Messages...)
		if r.SystemMessage != nil {
			callMsgs = append([]messages.Message{*r.SystemMessage}, callMsgs...)
		} else if r.SystemPrompt != "" {
			callMsgs = append([]messages.Message{messages.System(r.SystemPrompt)}, callMsgs...)
		}
		full, err := call(c, callModel, callMsgs)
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

// prepareModelCall re-prepares the actual model call from the request the
// middleware chain produced — the woca twin of the fork's prepareModelCall
// (create_agent.go:2885, whose innermost handler re-binds per call instead
// of using the pre-bound model). The request's Model must be a
// language.ChatModel and its Tools entries coretools.Tool (the fork's
// checks: create_agent.go's handler typing and toolsFromAny). A request
// that still matches what assembly bound — same model, same tool entries —
// returns bound itself: no allocation, no rebind (the common path).
//
// A diverging request goes through the same chain assembly applies
// (agent.go's build and SetModel): a swapped model enters as
// model.Observe(a.wrapModels(m)) — wrappers inside, observation outermost,
// so swapped calls still record chat spans and keep wrapper semantics —
// then binds the resolved tools, rebind last. A changed tools list on the
// same model rebinds the tools on the bound (wrapped) stack: BindTools
// replaces the bound set (adapters return fresh bound copies), so a
// narrowed or emptied list rebinds exactly what the middleware asked the
// model to see.
//
// ToolChoice and ResponseFormat overrides stay unsupported — woca has no
// structured-output face — the fields ride the request for middleware
// visibility only.
func (a *Agent) prepareModelCall(r middleware.ModelRequest, bound language.ChatModel, boundTools []coretools.Tool) (language.ChatModel, error) {
	m, ok := r.Model.(language.ChatModel)
	if !ok || m == nil {
		return nil, fmt.Errorf("agent: ModelRequest.Model must be a language.ChatModel, got %T", r.Model)
	}
	if m == bound && sameRequestTools(r.Tools, boundTools) {
		return bound, nil
	}
	tools := make([]coretools.Tool, 0, len(r.Tools))
	for _, entry := range r.Tools {
		t, ok := entry.(coretools.Tool)
		if !ok {
			return nil, fmt.Errorf("agent: expected core/tools.Tool in ModelRequest.Tools, got %T", entry)
		}
		tools = append(tools, t)
	}
	if m != bound {
		m = model.Observe(a.wrapModels(m))
		if len(tools) > 0 && m.Capabilities().ToolCalling {
			b, err := m.BindTools(tools)
			if err != nil {
				return nil, fmt.Errorf("agent: bind tools: %w", err)
			}
			m = a.rebind(b)
		}
		return m, nil
	}
	if m.Capabilities().ToolCalling {
		b, err := m.BindTools(tools)
		if err != nil {
			return nil, fmt.Errorf("agent: bind tools: %w", err)
		}
		m = a.rebind(b)
	}
	return m, nil
}

// sameRequestTools reports whether the request's tool entries are exactly
// the entries the request was constructed from (the bound tool list
// snapshot) — nothing rebind-worthy changed. NewModelRequest defensively
// copies the slice, so the comparison is per entry: exact interface
// identity for comparable dynamic types, name identity for uncomparable
// value-type tools. Order matters — a reordered list rebinds, the bind's
// schema order following the request.
func sameRequestTools(reqTools []any, bound []coretools.Tool) bool {
	if len(reqTools) != len(bound) {
		return false
	}
	for i := range reqTools {
		t, ok := reqTools[i].(coretools.Tool)
		if !ok || !sameToolEntry(t, bound[i]) {
			return false
		}
	}
	return true
}

// sameToolEntry compares two tool entries for identity without panicking
// on uncomparable dynamic types: value-type tools (coretools.Func/Simple
// carry func fields, and woca's MCP tools are Func values) make == a
// runtime panic, so those fall back to name identity — the same key the
// registry and sameToolSets dedupe on.
func sameToolEntry(a, b coretools.Tool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta := reflect.TypeOf(a)
	if ta != reflect.TypeOf(b) {
		return false
	}
	if ta.Comparable() {
		return a == b
	}
	return a.Name() == b.Name()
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

// --- Run-scoped once-hooks (BeforeAgent/AfterAgent) ----------------------
//
// The fork runs before_agent/after_agent as dedicated graph nodes around the
// model<->tools loop, once per invocation (create_agent.go's
// buildBeforeAgentNode/buildAfterAgentNode). woca's loop is a custom graph
// with no such nodes, so the hooks ride the run lifecycle instead:
// BeforeAgent's update merges into the initial state the graph starts from
// (agentrun.go's runTurn/streamWithBudget, at NewState assembly), AfterAgent
// runs at the invocation's terminal state (Invoke/Resume returns, the stream
// iterators' end). A per-invocation scope (runHookScope) carries the
// once-flags: Invoke's internal retries (compaction, output-limit recovery)
// replay the recorded update instead of re-running the hooks, and Resume
// never applies it — the injections are already in the checkpointed history.

// runHookScope is one driver invocation's run-hook carrier: the BeforeAgent
// once-flag with the recorded update (replayed onto Invoke's retry attempts
// rather than re-running the hooks) and the AfterAgent arming (the graph
// executed; the terminal state snapshot). It rides the invocation's context
// keyed by the agent instance, so a subagent's nested invocation (the same
// inherited middleware stack, a different Agent) gets its own scope instead
// of inheriting the parent's once-flags.
type runHookScope struct {
	mu        sync.Mutex
	beforeRan bool
	beforeUpd map[string]any
	// initial is the first attempt's post-merge initial state — the after
	// hooks' fallback terminal snapshot when a run dies before producing
	// values (an errored graph invoke returns no state).
	initial  map[string]any
	graphRan bool
	terminal map[string]any
	afterRan bool
}

// runHookScopeKey scopes the carrier per agent (see runHookScope).
type runHookScopeKey struct{ agent *Agent }

// beginRunHooks arms the run hooks for one invocation, installing a fresh
// scope unless the ctx already carries one for THIS agent. No scope (and no
// downstream work) when no middleware implements either hook: the run paths
// stay untouched — the same zero-overhead gate the node wrap paths use.
func (a *Agent) beginRunHooks(ctx context.Context) context.Context {
	if runHookScopeOf(ctx, a) != nil || !a.hasRunHooks() {
		return ctx
	}
	return context.WithValue(ctx, runHookScopeKey{agent: a}, &runHookScope{})
}

// runHookScopeOf returns the invocation's scope for this agent (nil when the
// ctx was never armed — direct internal callers; the hooks then run
// unguarded, single-shot).
func runHookScopeOf(ctx context.Context, a *Agent) *runHookScope {
	s, _ := ctx.Value(runHookScopeKey{agent: a}).(*runHookScope)
	return s
}

// recordedBefore returns the already-applied BeforeAgent update (ok=false
// when the hooks have not run for this invocation yet).
func (s *runHookScope) recordedBefore() (update map[string]any, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.beforeUpd, s.beforeRan
}

// recordBefore marks the BeforeAgent hooks done, keeping the accumulated
// update (for retry replay) and the merged initial state (the after hooks'
// fallback snapshot).
func (s *runHookScope) recordBefore(update, initial map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeRan = true
	s.beforeUpd = update
	s.initial = initial
}

// noteGraphRun arms the after hooks (the graph executed) and records the
// latest non-nil terminal snapshot — a later attempt's values supersede an
// earlier one's across Invoke's retry paths.
func (s *runHookScope) noteGraphRun(values map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.graphRan = true
	if values != nil {
		s.terminal = values
	}
}

// finishAfter claims the invocation's single after run, returning the
// terminal snapshot (the invocation's initial state as the fallback for a
// run that produced no values). ok=false when the after hooks already ran
// (a re-ranged stream) or the graph never executed (a failed before hook, a
// pre-graph check failure — nothing started, nothing to clean up).
func (s *runHookScope) finishAfter() (state map[string]any, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.afterRan || !s.graphRan {
		s.afterRan = true
		return nil, false
	}
	s.afterRan = true
	if s.terminal != nil {
		return s.terminal, true
	}
	return s.initial, true
}

// cloneRunState shallow-copies a state map (the fork hands before_agent a
// clone; hook writes land in the copy the graph input is built from).
func cloneRunState(state map[string]any) map[string]any {
	out := make(map[string]any, len(state)+2)
	maps.Copy(out, state)
	return out
}

// mergeBeforeAgentUpdate merges one BeforeAgent update into a state map
// under the initial-seeding semantics: "messages" rides MessagesReducer —
// the same path NewState's seeding goes through, so an injection appends
// (with ID replacement) instead of replacing the conversation — the other
// woca-owned channel keys are dropped (the woca reducers own their
// semantics, mirroring middlewareStateFields' skip), the create_agent-only
// keys fail the run (the same fail-fast blacklist applyMiddlewareCommand
// enforces: woca has no jump graph), and anything else lands in the map and
// rides its channel at input consumption (contributed keys through their
// registered reducer, unknown keys through langgraph's implicit LastValue).
func mergeBeforeAgentUpdate(state, update map[string]any) error {
	if update == nil {
		return nil
	}
	for k, v := range update {
		switch k {
		case "jump_to", "structured_response":
			return fmt.Errorf("agent: before_agent update key %q is not supported by the woca graph", k)
		case "messages":
			extra, ok := v.([]messages.Message)
			if !ok {
				return fmt.Errorf("agent: before_agent update messages must be []messages.Message, got %T", v)
			}
			state["messages"] = MessagesReducer(state["messages"], extra)
		default:
			if wocaStateKeys[k] {
				continue
			}
			state[k] = v
		}
	}
	return nil
}

// applyBeforeAgent runs the BeforeAgent hooks once per invocation against
// the invocation's initial state (NewState's assembly: messages plus
// channels) and merges their accumulated update into the state the graph
// starts from — the fork's before_agent node semantics, executed at the run
// entry instead of a graph node. Hooks run in registration order and later
// hooks see earlier hooks' writes (the fork accumulates into the state it
// hands the next hook). An already-applied invocation (Invoke's compaction
// and output-limit retries re-enter runTurn under the same scoped ctx)
// replays the recorded update onto the fresh attempt's state: the
// injections survive the retry without double-firing the hooks.
func (a *Agent) applyBeforeAgent(ctx context.Context, state map[string]any) (map[string]any, error) {
	if !a.hasBeforeAgentHook() {
		return state, nil
	}
	if scope := runHookScopeOf(ctx, a); scope != nil {
		if update, done := scope.recordedBefore(); done {
			work := cloneRunState(state)
			if err := mergeBeforeAgentUpdate(work, update); err != nil {
				return nil, err
			}
			return work, nil
		}
	}
	work := cloneRunState(state)
	delta := map[string]any{}
	for _, mw := range a.middlewares {
		hook, ok := mw.(agents.BeforeAgentHook)
		if !ok {
			continue
		}
		update, err := hook.BeforeAgent(ctx, work)
		if err != nil {
			return nil, fmt.Errorf("agent: before_agent hook: %w", err)
		}
		// The same merge into the working state (the next hook's view, and
		// the graph input) and the recorded delta (the replay source): both
		// accumulate messages through the reducer, so a replay of the delta
		// onto a fresh attempt reproduces this attempt's merge exactly.
		if err := mergeBeforeAgentUpdate(work, update); err != nil {
			return nil, err
		}
		if err := mergeBeforeAgentUpdate(delta, update); err != nil {
			return nil, err
		}
	}
	if scope := runHookScopeOf(ctx, a); scope != nil {
		scope.recordBefore(delta, work)
	}
	return work, nil
}

// finishRunHooks runs the AfterAgent hooks at an invocation's terminal
// state — whatever the ending: normal completion, an error result, an
// interrupt-driven pause (each is terminal for ITS invocation; a resumed
// run is a new one that fires them again at its own ending). The hooks are
// the cleanup slot (fork precedent: ShellToolMiddleware closing sessions):
// woca rebuilds state per run, so an update-returning hook's (AfterAgentUpdateHook)
// update is deliberately NOT written back, and a hook error is logged, never
// fatal — the asymmetry with BeforeAgent (whose errors fail the run cleanly
// before anything started) is intentional: the run already produced its
// result, and a cleanup error must not bury it.
func (a *Agent) finishRunHooks(ctx context.Context) {
	if !a.hasAfterAgentHook() {
		return
	}
	scope := runHookScopeOf(ctx, a)
	if scope == nil {
		return
	}
	state, ok := scope.finishAfter()
	if !ok {
		return
	}
	if state == nil {
		state = map[string]any{}
	}
	for _, mw := range a.middlewares {
		// Update variant first — Go forbids one type implementing both
		// shapes, and the fork's after_agent node checks this one first.
		if h, ok := mw.(agents.AfterAgentUpdateHook); ok {
			if _, err := h.AfterAgent(ctx, state); err != nil {
				a.logAfterAgentError(err)
			}
			continue
		}
		if h, ok := mw.(agents.AfterAgentHook); ok {
			if err := h.AfterAgent(ctx, state); err != nil {
				a.logAfterAgentError(err)
			}
		}
	}
}

// logAfterAgentError records an after-hook failure through the observability
// seam when one is wired — never fatal (see finishRunHooks).
func (a *Agent) logAfterAgentError(err error) {
	if a.obs != nil {
		a.obs.Log("warn", "after_agent", map[string]any{"error": err.Error()})
	}
}

// afterAgentStream wraps a driver-level chunk stream so the after hooks run
// when the stream reaches its end — completion, a terminal error chunk, a
// pause chunk, or the consumer walking away (its yield returns false and the
// producer unwinds through this wrapper's defer). The values-mode snapshots
// flowing past become the terminal state (the last one wins). Passthrough,
// zero overhead, when no middleware implements an after hook.
func (a *Agent) afterAgentStream(ctx context.Context, stream iter.Seq2[lggraph.StreamChunk, error]) iter.Seq2[lggraph.StreamChunk, error] {
	if !a.hasAfterAgentHook() {
		return stream
	}
	return func(yield func(lggraph.StreamChunk, error) bool) {
		defer a.finishRunHooks(ctx)
		// Iteration started: the graph is executing — an errored or paused
		// first chunk must still count as the run having run.
		if scope := runHookScopeOf(ctx, a); scope != nil {
			scope.noteGraphRun(nil)
		}
		stream(func(c lggraph.StreamChunk, err error) bool {
			if c.Mode == lggraph.StreamValues {
				if m, ok := c.Payload.(map[string]any); ok {
					if scope := runHookScopeOf(ctx, a); scope != nil {
						scope.noteGraphRun(m)
					}
				}
			}
			return yield(c, err)
		})
	}
}

// hasBeforeAgentHook reports whether any configured middleware implements
// the before hook (the run paths' zero-overhead gate).
func (a *Agent) hasBeforeAgentHook() bool {
	for _, mw := range a.middlewares {
		if _, ok := mw.(agents.BeforeAgentHook); ok {
			return true
		}
	}
	return false
}

// hasAfterAgentHook reports whether any configured middleware implements an
// after hook shape (error-only or update-returning — the run paths'
// zero-overhead gate).
func (a *Agent) hasAfterAgentHook() bool {
	for _, mw := range a.middlewares {
		switch mw.(type) {
		case agents.AfterAgentUpdateHook:
			return true
		case agents.AfterAgentHook:
			return true
		}
	}
	return false
}

// hasRunHooks reports whether the stack carries any run-scoped hook.
func (a *Agent) hasRunHooks() bool {
	return a.hasBeforeAgentHook() || a.hasAfterAgentHook()
}
