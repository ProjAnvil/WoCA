package agent

// Middleware-plane tests: the fork-vocabulary stack (WrapModelCall /
// WrapToolCall / WrapModelStreamHook / StateSchemaContributor /
// ToolProvider / BeforeAgent / AfterAgent) executed by the woca graph's
// own nodes and run lifecycle. Every case pins a ruling from the design:
// nesting order, request construction, response rewriting, command
// application, fail-fast on unsupported keys, permission orthogonality,
// and subagent inheritance.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/core/schema"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"
	"github.com/projanvil/langchain-golang/langgraph/channels"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/tools"
)

// recordingMiddleware is a WrapModelCall middleware that records its
// invocation and can rewrite the response.
type recordingMiddleware struct {
	name    string
	order   *[]string
	rewrite string
	sawReq  *middleware.ModelRequest
}

func (m *recordingMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	*m.order = append(*m.order, m.name)
	req := request
	m.sawReq = &req
	resp, err := handler(ctx, request)
	if err != nil {
		return resp, err
	}
	if m.rewrite != "" && len(resp.Result) > 0 {
		rewritten := resp.Result[0]
		rewritten.Content = m.rewrite
		resp.Result = []messages.Message{rewritten}
	}
	return resp, nil
}

// newMiddlewareAgent builds an agent around a scripted model whose replies
// are fixed, for driving the model middleware path synchronously.
func newMiddlewareAgent(t *testing.T, mws ...any) *Agent {
	t.Helper()
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("raw reply")))
	a, err := New(Config{
		Model:       model,
		Registry:    tools.NewRegistry(t.TempDir()),
		Middlewares: mws,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Given two WrapModelCall middlewares registered [A, B],
// When the chain runs,
// Then A receives the request first — registration order is execution
// order for the outermost wrap (the fork's nesting rule).
func TestModelMiddlewareNestsOutermostFirst(t *testing.T) {
	var order []string
	a := newMiddlewareAgent(t,
		&recordingMiddleware{name: "A", order: &order},
		&recordingMiddleware{name: "B", order: &order})
	update, err := a.runModelMiddleware(t.Context(), map[string]any{"messages": []messages.Message{messages.Human("hi")}},
		[]messages.Message{messages.System("the prompt"), messages.Human("hi")},
		func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
			return messages.AI("raw reply"), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "A,B" {
		t.Fatalf("execution order = %v, want A,B", order)
	}
	if got := update["messages"].([]messages.Message); len(got) != 1 || got[0].Content != "raw reply" {
		t.Fatalf("update messages = %+v, want the raw reply", got)
	}
}

// Given a conversation with the assembled system prompt as its leading
// message,
// When the middleware chain runs,
// Then the request lifts that message into SystemPrompt, Messages excludes
// it, and the bound tools and live state ride along.
func TestModelMiddlewareLiftsTheSystemPrompt(t *testing.T) {
	var saw *middleware.ModelRequest
	mw := &recordingMiddleware{name: "A", order: &[]string{}}
	a := newMiddlewareAgent(t, mw)
	state := map[string]any{"messages": []messages.Message{messages.Human("hi")}}
	if _, err := a.runModelMiddleware(t.Context(), state,
		[]messages.Message{messages.System("the assembled prompt"), messages.Human("hi")},
		func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
			if len(msgs) == 0 || msgs[0].Role != messages.RoleSystem || msgs[0].Content != "the assembled prompt" {
				t.Fatalf("inner handler messages = %+v, want the system message re-assembled at the head", msgs)
			}
			return messages.AI("ok"), nil
		}); err != nil {
		t.Fatal(err)
	}
	saw = mw.sawReq
	if saw == nil || saw.SystemPromptText() != "the assembled prompt" {
		t.Fatalf("request system prompt = %+v, want the lifted prompt", saw)
	}
	if saw != nil && len(saw.Messages) != 1 {
		t.Fatalf("request messages = %+v, want the system message excluded", saw.Messages)
	}
}

// Given a middleware that rewrites the reply text,
// When the chain completes,
// Then the node's update carries the rewritten content.
func TestModelMiddlewareRewritesTheResponse(t *testing.T) {
	a := newMiddlewareAgent(t, &recordingMiddleware{name: "A", order: &[]string{}, rewrite: "rewritten"})
	update, err := a.runModelMiddleware(t.Context(), nil,
		[]messages.Message{messages.Human("hi")},
		func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
			return messages.AI("raw reply"), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if got := update["messages"].([]messages.Message); got[0].Content != "rewritten" {
		t.Fatalf("reply = %q, want the rewrite", got[0].Content)
	}
}

// counterReducer counts merges into a middleware-contributed channel.
func counterReducer(existing, update any) (any, error) {
	if existing == nil {
		return update, nil
	}
	e, _ := existing.(int)
	u, _ := update.(int)
	return e + u, nil
}

// countingMiddleware contributes a state field and writes it through a
// command.
type countingMiddleware struct {
	commands []*middleware.Command
}

func (m *countingMiddleware) StateSchema() []middleware.StateField {
	return []middleware.StateField{{Name: "tally", Reducer: counterReducer}}
}

// Given a middleware returning an ExtendedModelResponse with a Command
// writing "messages" and a contributed state key,
// When the command is applied,
// Then the message batch appends and the state key rides its registered
// reducer; the create_agent-only keys fail the run instead.
func TestApplyMiddlewareCommandAppendsMessagesAndStateKeys(t *testing.T) {
	update := map[string]any{"messages": []messages.Message{messages.AI("reply")}}
	cmd := &middleware.Command{Update: map[string]any{
		"tally": 1,
	}}
	if err := applyMiddlewareCommand(update, cmd); err != nil {
		t.Fatal(err)
	}
	if v, ok := update["tally"].(int); !ok || v != 1 {
		t.Fatalf("tally = %v, want the state write", update["tally"])
	}
	cmd = &middleware.Command{Update: map[string]any{
		"messages": []messages.Message{messages.Human("injected")},
	}}
	if err := applyMiddlewareCommand(update, cmd); err != nil {
		t.Fatal(err)
	}
	if got := update["messages"].([]messages.Message); len(got) != 2 {
		t.Fatalf("messages after command = %d entries, want the append", len(got))
	}
	for _, key := range []string{"jump_to", "structured_response"} {
		err := applyMiddlewareCommand(map[string]any{"messages": []messages.Message{}}, &middleware.Command{Update: map[string]any{key: "model"}})
		if err == nil || !strings.Contains(err.Error(), "is not supported by the woca graph") {
			t.Fatalf("command key %q = %v, want the unsupported error", key, err)
		}
	}
}

// Given an agent with no model middleware,
// When the model node picks its path,
// Then the chain helpers report absent and middlewareOf drops hookless
// entries — the zero-middleware loop stays byte-identical.
func TestZeroMiddlewareKeepsThePlainPath(t *testing.T) {
	a := newMiddlewareAgent(t, "not a middleware")
	if a.hasModelMiddleware() || a.hasToolMiddleware() {
		t.Fatal("a hookless middleware must be dropped at construction")
	}
	if len(a.middlewares) != 0 {
		t.Fatalf("middlewares = %v, want empty", a.middlewares)
	}
}

// toolRewriteMiddleware rewrites a tool call's args before execution.
type toolRewriteMiddleware struct{}

func (toolRewriteMiddleware) WrapToolCall(ctx context.Context, request middleware.ToolCallRequest, handler middleware.ToolHandler) (messages.Message, error) {
	if request.ToolCall.Name == "Grep" {
		rewritten := request.ToolCall
		rewritten.Args = map[string]any{"pattern": "rewritten-pattern"}
		request = request.Override(middleware.WithToolCall(rewritten))
	}
	return handler(ctx, request)
}

// Given a WrapToolCall middleware rewriting a call's args,
// When a tool call runs through the chain,
// Then the executor sees the rewritten args — and the permission gate has
// already decided upstream (orthogonal layers, not a wrapper of the gate).
func TestToolMiddlewareRewritesArgsBeforeExecution(t *testing.T) {
	a := newMiddlewareAgent(t, toolRewriteMiddleware{})
	var executed string
	msg, err := a.runToolMiddleware(t.Context(), nil,
		messages.ToolCall{Name: "Grep", Args: map[string]any{"pattern": "original"}, ID: "call-1"},
		func(ctx context.Context, name string, args map[string]any) messages.Message {
			executed = args["pattern"].(string)
			return messages.Tool("call-1", "results")
		})
	if err != nil {
		t.Fatal(err)
	}
	if executed != "rewritten-pattern" {
		t.Fatalf("executed pattern = %q, want the rewrite", executed)
	}
	if msg.Content != "results" {
		t.Fatalf("result = %q, want the inner content", msg.Content)
	}
}

// Given a middleware implementing StateSchemaContributor,
// When the agent assembles,
// Then the state fields surface — and woca-owned key contributions are
// skipped (the woca reducers own their semantics).
func TestAssemblyCollectsContributions(t *testing.T) {
	a := newMiddlewareAgent(t, &countingMiddleware{})
	fields := a.middlewareStateFields()
	if len(fields) != 1 || fields[0].Name != "tally" {
		t.Fatalf("state fields = %+v, want the tally contribution", fields)
	}
	b := newMiddlewareAgent(t, &messagesMiddleware{})
	if got := b.middlewareStateFields(); len(got) != 0 {
		t.Fatalf("woca-key contributions must be skipped, got %+v", got)
	}
}

// messagesMiddleware contributes a woca-owned state key — it must be
// skipped by the collector (the woca reducer owns the semantics).
type messagesMiddleware struct{}

func (messagesMiddleware) StateSchema() []middleware.StateField {
	return []middleware.StateField{{Name: "messages", Reducer: channels.LastValueReducer}}
}

// Given a parent agent configured with model middleware,
// When a subagent is built,
// Then the child carries the same middleware stack (including the model
// wrappers, which the old inheritance seam dropped) — interception does
// not stop at the Task boundary.
func TestSubagentsInheritTheMiddlewareStack(t *testing.T) {
	a := newMiddlewareAgent(t, &recordingMiddleware{name: "A", order: &[]string{}})
	child, err := a.newSubagent(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !child.hasModelMiddleware() {
		t.Fatal("the subagent must inherit the model middleware stack")
	}
	if len(child.modelWrappers) != len(a.modelWrappers) {
		t.Fatalf("child model wrappers = %d, want %d (inherited)", len(child.modelWrappers), len(a.modelWrappers))
	}
}

// streamHookMiddleware implements WrapModelStreamHook in the fork PII
// middleware's shape — its own rewrite applies to the text first, then the
// inner transform (next(own(text)), middleware/pii.go:844-855) — logging
// every text it observes so composition order is observable.
type streamHookMiddleware struct {
	name  string
	log   *[]string
	apply func(text string) string
}

func (m *streamHookMiddleware) TransformModelStream(next middleware.DeltaTransform) middleware.DeltaTransform {
	return func(text string) string {
		*m.log = append(*m.log, m.name+"("+text+")")
		return next(m.apply(text))
	}
}

// Given two WrapModelStreamHook middlewares registered [upper, bracket],
// When the streaming loop composes the delta transform,
// Then the first-registered middleware is outermost — its transform runs
// first on the raw delta and the second sees the first's output — the
// fork's backward-fold rule (create_agent.go:3364-3375: mws[0] wraps all
// the others, ordering identically to WrapModelCall nesting).
func TestStreamTransformComposesOutermostFirst(t *testing.T) {
	var log []string
	a := newMiddlewareAgent(t,
		&streamHookMiddleware{name: "upper", log: &log, apply: strings.ToUpper},
		&streamHookMiddleware{name: "bracket", log: &log, apply: func(text string) string {
			return "[" + text + "]"
		}})
	transform := a.streamDeltaTransform()
	if transform == nil {
		t.Fatal("streamDeltaTransform = nil, want the composed transform")
	}
	if got := transform("hi"); got != "[HI]" {
		t.Fatalf("transformed delta = %q, want [HI]", got)
	}
	if want := "upper(hi),bracket(HI)"; strings.Join(log, ",") != want {
		t.Fatalf("composition trace = %v, want [%s]: the first-registered middleware must be outermost", log, want)
	}
}

// Given an agent with no middleware, and one whose only middleware
// implements no stream hook,
// When the streaming loop asks for the composed delta transform,
// Then it gets nil both times — the zero-overhead gate keeps the emission
// sites byte-identical to the un-instrumented loop.
func TestStreamTransformAbsentWithoutStreamHook(t *testing.T) {
	a := newMiddlewareAgent(t)
	if a.streamDeltaTransform() != nil {
		t.Fatal("zero middleware must compose no transform")
	}
	b := newMiddlewareAgent(t, &recordingMiddleware{name: "A", order: &[]string{}})
	if b.streamDeltaTransform() != nil {
		t.Fatal("a middleware without WrapModelStreamHook must compose no transform")
	}
}

// newStreamingModel builds a fake model that replays the given chunks
// verbatim on its streaming path, for driving the model node's delta
// emission end to end.
func newStreamingModel(t *testing.T, chunks ...messages.Message) *language.FakeChatModel {
	t.Helper()
	return language.NewFakeChatModel(language.WithStreamChunks(chunks...))
}

// pumpStreamDeltas runs one streaming turn and returns the emitted string
// deltas plus the final AI reply text.
func pumpStreamDeltas(t *testing.T, a *Agent) (deltas []string, final string) {
	t.Helper()
	for chunk, err := range a.Stream(t.Context(), []messages.Message{messages.Human("go")}, "t") {
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		if chunk.Mode == lggraph.StreamCustom {
			if s, ok := chunk.Payload.(string); ok {
				deltas = append(deltas, s)
			}
		}
		if chunk.Mode == lggraph.StreamValues {
			if m, ok := chunk.Payload.(map[string]any); ok {
				if msgs := MessagesFrom(m); len(msgs) > 0 {
					final = msgs[len(msgs)-1].Content
				}
			}
		}
	}
	return deltas, final
}

// Given a model streaming two text chunks and no stream-hook middleware
// (a zero stack, and a WrapToolCall-only middleware that keeps the
// live-delta path),
// When the turn streams,
// Then the emitted deltas are the raw chunks, unchanged, and the reply
// carries the raw text.
func TestStreamDeltasPassThroughWithoutStreamHook(t *testing.T) {
	for _, tt := range []struct {
		name string
		mws  []any
	}{
		{"zero middleware", nil},
		{"middleware without the stream hook", []any{toolRewriteMiddleware{}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, err := New(Config{
				Model:          newStreamingModel(t, messages.AI("alpha "), messages.AI("beta")),
				Registry:       tools.NewRegistry(t.TempDir()),
				Middlewares:    tt.mws,
				SystemPrompt:   "test",
				PermissionMode: config.ModeBypass,
			})
			if err != nil {
				t.Fatal(err)
			}
			deltas, final := pumpStreamDeltas(t, a)
			if strings.Join(deltas, "|") != "alpha |beta" {
				t.Fatalf("emitted deltas = %q, want the raw chunks", deltas)
			}
			if final != "alpha beta" {
				t.Fatalf("reply = %q, want the raw text", final)
			}
		})
	}
}

// Given a stream transform that erases the token SECRET (delta "SECRET"
// transforms to empty),
// When the turn streams,
// Then the empty-result delta is suppressed from the stream while the raw
// chunk still feeds the accumulation, and the assembled reply carries the
// transform applied to the full raw text (the fork rewrites the assembled
// model_end message too, create_agent.go:3460-3494 — so the reply equals
// the concatenated transformed deltas for an idempotent transform).
func TestStreamTransformSuppressesDeltasAndTransformsTheReply(t *testing.T) {
	a, err := New(Config{
		Model: newStreamingModel(t,
			messages.AI("keep "), messages.AI("SECRET"), messages.AI(" tail")),
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			&streamHookMiddleware{name: "redact", log: &[]string{}, apply: func(text string) string {
				return strings.ReplaceAll(text, "SECRET", "")
			}},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	deltas, final := pumpStreamDeltas(t, a)
	if strings.Join(deltas, "|") != "keep | tail" {
		t.Fatalf("emitted deltas = %q, want the SECRET delta suppressed", deltas)
	}
	if final != "keep  tail" {
		t.Fatalf("reply = %q, want the transformed full text %q", final, "keep  tail")
	}
	if joined := strings.Join(deltas, ""); joined != final {
		t.Fatalf("concat(deltas) = %q, want it to match the reply %q", joined, final)
	}
}

// wrapRewriteMiddleware is a WrapModelCall middleware that embeds the reply
// content the chain observed, proving what the inner call returned.
type wrapRewriteMiddleware struct {
	saw string
}

func (m *wrapRewriteMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	resp, err := handler(ctx, request)
	if err != nil {
		return resp, err
	}
	if len(resp.Result) > 0 {
		m.saw = resp.Result[0].Content
		rewritten := resp.Result[0]
		rewritten.Content = "chain:[" + m.saw + "]"
		resp.Result = []messages.Message{rewritten}
	}
	return resp, nil
}

// Given a WrapModelCall middleware rewriting the final reply and a stream
// transform uppercasing text,
// When the turn runs through the middleware path,
// Then the transform runs inside the model call — the chain observes and
// rewrites the TRANSFORMED reply (the fork applies the delta transform
// within the streaming model call; the wrap chain composes around it,
// create_agent.go:3341-3511) — and the held reply is emitted once, whole.
func TestStreamTransformComposesWithWrapModelCallRewrite(t *testing.T) {
	wrap := &wrapRewriteMiddleware{}
	a, err := New(Config{
		Model:    newStreamingModel(t, messages.AI("raw "), messages.AI("reply")),
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			wrap,
			&streamHookMiddleware{name: "upper", log: &[]string{}, apply: strings.ToUpper},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	deltas, final := pumpStreamDeltas(t, a)
	if wrap.saw != "RAW REPLY" {
		t.Fatalf("chain observed %q, want the stream-transformed reply", wrap.saw)
	}
	if final != "chain:[RAW REPLY]" {
		t.Fatalf("reply = %q, want the rewrite composed over the transformed text", final)
	}
	if strings.Join(deltas, "|") != "chain:[RAW REPLY]" {
		t.Fatalf("emitted = %q, want the held reply emitted once, whole", deltas)
	}
}

// chainRecorder is a ModelWrapper that counts WrapModel applications and,
// through the recordedModel decorator it installs, records the tool names
// of every BindTools the wrapped stack receives — the observable trace of
// the assembly and per-call rebind chain (Config.ModelWrappers is the
// registration seam prepareModelCall re-applies).
type chainRecorder struct {
	wraps int
	binds []string
}

func (r *chainRecorder) WrapModel(m language.ChatModel) language.ChatModel {
	r.wraps++
	return &recordedModel{ChatModel: m, r: r}
}

// recordedModel delegates everything to the wrapped model but records each
// BindTools call — the bind every rebind path must make.
type recordedModel struct {
	language.ChatModel
	r *chainRecorder
}

func (m *recordedModel) BindTools(tools []coretools.Tool) (language.ChatModel, error) {
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name()
	}
	m.r.binds = append(m.r.binds, strings.Join(names, ","))
	return m.ChatModel.BindTools(tools)
}

// swapMiddleware replaces the request's model for the remainder of the
// chain (the ModelFallbackMiddleware shape).
type swapMiddleware struct {
	other language.ChatModel
}

func (m swapMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	overridden, err := request.Override(middleware.WithModel(m.other))
	if err != nil {
		return middleware.ModelResponse{}, err
	}
	return handler(ctx, overridden)
}

// narrowMiddleware narrows the request's tools to the named subset.
type narrowMiddleware struct {
	keep map[string]bool
}

func (m narrowMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	narrowed := make([]any, 0, len(request.Tools))
	for _, entry := range request.Tools {
		if t, ok := entry.(coretools.Tool); ok && m.keep[t.Name()] {
			narrowed = append(narrowed, t)
		}
	}
	overridden, err := request.Override(middleware.WithTools(narrowed))
	if err != nil {
		return middleware.ModelResponse{}, err
	}
	return handler(ctx, overridden)
}

// newTestTool builds a minimal named tool for bind assertions.
func newTestTool(t *testing.T, name string) coretools.Tool {
	t.Helper()
	tool, err := coretools.NewFunc(name, name+" tool",
		schema.Object(map[string]schema.Schema{"x": schema.String("x")}, "x"),
		func(ctx context.Context, input map[string]any) (coretools.Result, error) {
			return coretools.Result{Content: name}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// newToolCallingModel builds a fake model that can bind tools and answers
// with the given scripted reply — the tool path of the per-call rebinds.
func newToolCallingModel(reply string) *language.FakeChatModel {
	return language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true, Streaming: true, UsageMetadata: true}),
		language.WithResponses(messages.AI(reply)),
	)
}

// invokeCall is a runModelMiddleware call stub that answers through the
// model it was handed — the reply proves WHICH model the request resolved
// to.
func invokeCall(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
	return model.Invoke(ctx, msgs)
}

// Given a WrapModelCall middleware swapping the request's model,
// When the chain runs,
// Then the actual call runs the swapped model (the reply is its scripted
// response) through the same wrapper chain assembly applies — the swapped
// model entered wrapModels, received the tool bind, and was re-wrapped
// after it (prepareModelCall's per-call chain, mirroring the fork's
// prepareModelCall instead of using the pre-bound model).
func TestModelMiddlewareSwapRunsTheSwappedModelThroughTheWrapperChain(t *testing.T) {
	rec := &chainRecorder{}
	a, err := New(Config{
		Model:         language.NewFakeChatModel(language.WithResponses(messages.AI("primary reply"))),
		Registry:      tools.NewRegistry(t.TempDir()),
		Middlewares:   []any{swapMiddleware{other: newToolCallingModel("swapped reply")}},
		ModelWrappers: []ModelWrapper{rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	baseWraps, baseBinds := rec.wraps, len(rec.binds)
	update, err := a.runModelMiddleware(t.Context(), nil,
		[]messages.Message{messages.Human("hi")},
		invokeCall)
	if err != nil {
		t.Fatal(err)
	}
	if got := update["messages"].([]messages.Message); len(got) != 1 || got[0].Content != "swapped reply" {
		t.Fatalf("reply = %+v, want the swapped model's scripted response", got)
	}
	// Two WrapModel applications per swap: the entry wrap
	// (model.Observe(a.wrapModels(m))) and the post-bind rebind wrap. One
	// BindTools: the swapped stack receiving the request's tools.
	if rec.wraps != baseWraps+2 {
		t.Fatalf("wraps %d -> %d, want the swapped model through the wrapper chain (+2)", baseWraps, rec.wraps)
	}
	if len(rec.binds) != baseBinds+1 {
		t.Fatalf("binds = %v, want exactly one bind of the request's tools on the swapped stack", rec.binds)
	}
	// The one bind carries exactly the request's tool list, in order.
	want := make([]string, len(a.toolList))
	for i, tool := range a.toolList {
		want[i] = tool.Name()
	}
	if got := rec.binds[len(rec.binds)-1]; got != strings.Join(want, ",") {
		t.Fatalf("bound tools = %q, want exactly the request's tool list %v", got, want)
	}
}

// Given a WrapModelCall middleware narrowing the request's tools to one
// tool,
// When the chain runs,
// Then the rebound model receives exactly the narrowed binding — recorded
// by the BindTools the per-call rebind issues on the wrapped stack — and
// the reply still comes from the (same) bound model.
func TestModelMiddlewareToolsRewriteRebindsTheNarrowedTools(t *testing.T) {
	rec := &chainRecorder{}
	a, err := New(Config{
		Model:         newToolCallingModel("ok"),
		Registry:      tools.NewRegistry(t.TempDir()),
		ExtraTools:    []coretools.Tool{newTestTool(t, "alpha"), newTestTool(t, "beta")},
		Middlewares:   []any{narrowMiddleware{keep: map[string]bool{"alpha": true}}},
		ModelWrappers: []ModelWrapper{rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	baseBinds := len(rec.binds)
	update, err := a.runModelMiddleware(t.Context(), nil,
		[]messages.Message{messages.Human("hi")},
		invokeCall)
	if err != nil {
		t.Fatal(err)
	}
	if got := update["messages"].([]messages.Message); len(got) != 1 || got[0].Content != "ok" {
		t.Fatalf("reply = %+v, want the bound model's response", got)
	}
	if len(rec.binds) != baseBinds+1 || rec.binds[len(rec.binds)-1] != "alpha" {
		t.Fatalf("binds = %v, want the rebound binding narrowed to exactly alpha", rec.binds)
	}
}

// Given a WrapModelCall middleware that passes the request through
// unchanged,
// When the chain runs twice,
// Then no rebind happens — the wrap and bind counts stay at their assembly
// values and every call receives the bound model itself (identity): the
// common path stays allocation- and rebind-free.
func TestModelMiddlewareUnchangedRequestSkipsTheRebind(t *testing.T) {
	rec := &chainRecorder{}
	a, err := New(Config{
		Model:         newToolCallingModel("ok"),
		Registry:      tools.NewRegistry(t.TempDir()),
		Middlewares:   []any{&recordingMiddleware{name: "A", order: &[]string{}}},
		ModelWrappers: []ModelWrapper{rec},
	})
	if err != nil {
		t.Fatal(err)
	}
	baseWraps, baseBinds := rec.wraps, len(rec.binds)
	a.mu.Lock()
	bound := a.boundModel
	a.mu.Unlock()
	for range 2 {
		var passed language.ChatModel
		_, err := a.runModelMiddleware(t.Context(), nil,
			[]messages.Message{messages.Human("hi")},
			func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
				passed = model
				return messages.AI("ok"), nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if passed != bound {
			t.Fatalf("call received %T, want the bound model itself (no rebind)", passed)
		}
	}
	if rec.wraps != baseWraps || len(rec.binds) != baseBinds {
		t.Fatalf("unchanged request re-bound: wraps %d -> %d, binds %d -> %d", baseWraps, rec.wraps, baseBinds, len(rec.binds))
	}
}

// badModelMiddleware overrides the request's model with a non-ChatModel.
type badModelMiddleware struct{}

func (badModelMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	overridden, err := request.Override(middleware.WithModel("not a model"))
	if err != nil {
		return middleware.ModelResponse{}, err
	}
	return handler(ctx, overridden)
}

// Given a middleware overriding the request's model with a non-ChatModel,
// When the chain runs,
// Then the run fails with the explicit typing error (the fork's handler
// check) and the model call never starts.
func TestModelMiddlewareRejectsAModelOfTheWrongType(t *testing.T) {
	a := newMiddlewareAgent(t, badModelMiddleware{})
	called := false
	_, err := a.runModelMiddleware(t.Context(), nil,
		[]messages.Message{messages.Human("hi")},
		func(ctx context.Context, model language.ChatModel, msgs []messages.Message) (messages.Message, error) {
			called = true
			return messages.AI("unreachable"), nil
		})
	if err == nil || !strings.Contains(err.Error(), "language.ChatModel") {
		t.Fatalf("err = %v, want the explicit model typing error", err)
	}
	if called {
		t.Fatal("the call must not run when the model cannot be resolved")
	}
}

// badToolsMiddleware overrides the request's tools with a non-Tool entry.
type badToolsMiddleware struct{}

func (badToolsMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	overridden, err := request.Override(middleware.WithTools([]any{"bogus"}))
	if err != nil {
		return middleware.ModelResponse{}, err
	}
	return handler(ctx, overridden)
}

// Given a middleware overriding the request's tools with a non-Tool entry,
// When the chain runs,
// Then the run fails with the explicit typing error — the fork validates
// the same at create_agent.go's toolsFromAny.
func TestModelMiddlewareRejectsToolsOfTheWrongType(t *testing.T) {
	a := newMiddlewareAgent(t, badToolsMiddleware{})
	_, err := a.runModelMiddleware(t.Context(), nil,
		[]messages.Message{messages.Human("hi")},
		invokeCall)
	if err == nil || !strings.Contains(err.Error(), "core/tools.Tool") {
		t.Fatalf("err = %v, want the explicit tools typing error", err)
	}
}

// Given a WrapModelCall middleware swapping the request's model on a fully
// assembled agent,
// When the turn streams through the real model node,
// Then the streamed reply comes from the swapped model (the streaming loop
// runs the model the request resolved to, not the pre-bound one) and the
// swap rode the wrapper chain (the counting wrapper saw it).
func TestModelMiddlewareSwapTakesEffectOnTheStreamingPath(t *testing.T) {
	rec := &chainRecorder{}
	a, err := New(Config{
		Model:          newStreamingModel(t, messages.AI("primary "), messages.AI("stream")),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{swapMiddleware{other: newToolCallingModel("swapped stream")}},
		ModelWrappers:  []ModelWrapper{rec},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	baseWraps := rec.wraps
	deltas, final := pumpStreamDeltas(t, a)
	if final != "swapped stream" {
		t.Fatalf("reply = %q, want the swapped model's streamed text", final)
	}
	if strings.Join(deltas, "|") != "swapped stream" {
		t.Fatalf("emitted = %q, want the held swapped reply emitted once, whole", deltas)
	}
	if rec.wraps == baseWraps {
		t.Fatal("the swapped model never entered the wrapper chain")
	}
}

// beforeAgentMiddleware implements BeforeAgentHook, recording invocation
// order (its length is the run count) and returning a fixed update (or a
// failure).
type beforeAgentMiddleware struct {
	name   string
	order  *[]string
	update map[string]any
	err    error
}

func (m *beforeAgentMiddleware) BeforeAgent(ctx context.Context, state map[string]any) (map[string]any, error) {
	*m.order = append(*m.order, m.name)
	return m.update, m.err
}

// afterAgentUpdateMiddleware implements the update-returning after-hook
// shape (agents.AfterAgentUpdateHook), counting runs and capturing the
// terminal state it observed.
type afterAgentUpdateMiddleware struct {
	count  *int
	saw    map[string]any
	update map[string]any
	err    error
}

func (m *afterAgentUpdateMiddleware) AfterAgent(ctx context.Context, state map[string]any) (map[string]any, error) {
	*m.count++
	m.saw = state
	return m.update, m.err
}

// afterAgentCleanupMiddleware implements the error-only after-hook shape
// (agents.AfterAgentHook — the ShellToolMiddleware cleanup form).
type afterAgentCleanupMiddleware struct {
	count *int
	err   error
}

func (m *afterAgentCleanupMiddleware) AfterAgent(ctx context.Context, state map[string]any) error {
	*m.count++
	return m.err
}

// stateCaptureMiddleware is a WrapModelCall middleware recording the
// request's State and Messages — the observable reach of the first model
// call.
type stateCaptureMiddleware struct {
	ran   int
	state map[string]any
	msgs  []messages.Message
}

func (m *stateCaptureMiddleware) WrapModelCall(ctx context.Context, request middleware.ModelRequest, handler middleware.ModelHandler) (middleware.ModelResponse, error) {
	m.ran++
	m.state = request.State
	m.msgs = request.Messages
	return handler(ctx, request)
}

// Given a BeforeAgent middleware injecting a custom state key and a
// conversation message,
// When Invoke runs the turn,
// Then the update merged into the initial state the graph starts from: the
// custom key is visible in the WrapModelCall request's State, the injected
// message seeded the conversation through the seeding reducer (appended,
// not replacing it), and both survive into the transcript.
func TestBeforeAgentUpdateReachesTheFirstModelCall(t *testing.T) {
	wrap := &stateCaptureMiddleware{}
	before := &beforeAgentMiddleware{name: "inject", order: &[]string{}, update: map[string]any{
		"session_id": "s-42",
		"messages":   []messages.Message{messages.Human("injected context")},
	}}
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("reply"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{before, wrap},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-before-inject")
	if err != nil {
		t.Fatal(err)
	}
	if got := wrap.state["session_id"]; got != "s-42" {
		t.Fatalf("request state session_id = %v, want the before_agent injection", got)
	}
	found := false
	for _, m := range wrap.msgs {
		if m.Role == messages.RoleHuman && m.Content == "injected context" {
			found = true
		}
	}
	if !found {
		t.Fatalf("request messages = %+v, want the injected message seeded into the conversation", wrap.msgs)
	}
	if len(wrap.msgs) != 2 {
		t.Fatalf("request messages = %d entries, want the user input plus the injection (append, not replace)", len(wrap.msgs))
	}
	for _, m := range out {
		if m.Role == messages.RoleHuman && m.Content == "injected context" {
			return // persisted into the transcript
		}
	}
	t.Fatalf("transcript = %+v, want the injected message persisted", out)
}

// Given two BeforeAgent middlewares registered [A, B] and a WrapModelCall
// middleware,
// When Invoke runs,
// Then the before hooks run once each in registration order — first
// registered first — ahead of the first model call.
func TestBeforeAgentHooksRunInRegistrationOrder(t *testing.T) {
	var order []string
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{&beforeAgentMiddleware{name: "before-A", order: &order}, &beforeAgentMiddleware{name: "before-B", order: &order}, &recordingMiddleware{name: "model", order: &order}},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-before-order"); err != nil {
		t.Fatal(err)
	}
	if want := "before-A,before-B,model"; strings.Join(order, ",") != want {
		t.Fatalf("execution order = %v, want [%s]", order, want)
	}
}

// Given a BeforeAgent update carrying the create_agent-only key jump_to,
// When Invoke runs,
// Then the run fails with the explicit unsupported-key error before any
// model call, and the after hooks stay unarmed — nothing started, nothing
// to clean up (the Before/After error asymmetry's clean-fail side).
func TestBeforeAgentJumpToFailsTheRun(t *testing.T) {
	wrap := &stateCaptureMiddleware{}
	afterCount := 0
	a, err := New(Config{
		Model:    language.NewFakeChatModel(language.WithResponses(messages.AI("unreachable"))),
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			&beforeAgentMiddleware{name: "jump", order: &[]string{}, update: map[string]any{"jump_to": "model"}},
			wrap,
			&afterAgentCleanupMiddleware{count: &afterCount},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-before-jump")
	if err == nil || !strings.Contains(err.Error(), "is not supported by the woca graph") {
		t.Fatalf("err = %v, want the explicit jump_to unsupported error", err)
	}
	if wrap.ran != 0 {
		t.Fatal("the model call must not run when the before update is rejected")
	}
	if afterCount != 0 {
		t.Fatalf("after hook count = %d, want 0 (the run never started)", afterCount)
	}
}

// Given an invocation whose BeforeAgent already ran (Invoke's compaction
// and output-limit retries re-enter runTurn under one scoped ctx),
// When applyBeforeAgent runs again for a fresh attempt's state,
// Then the recorded update replays onto that state instead of the hooks
// re-running — once per invocation, injections preserved on every attempt.
func TestBeforeAgentReplaysItsUpdateOnRetries(t *testing.T) {
	before := &beforeAgentMiddleware{name: "inject", order: &[]string{}, update: map[string]any{"session_id": "s-7"}}
	a := newMiddlewareAgent(t, before)
	ctx := a.beginRunHooks(t.Context())
	first, err := a.applyBeforeAgent(ctx, map[string]any{"messages": []messages.Message{messages.Human("first")}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.applyBeforeAgent(ctx, map[string]any{"messages": []messages.Message{messages.Human("second")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(*before.order) != 1 {
		t.Fatalf("before hook ran %d times, want once per invocation", len(*before.order))
	}
	if got := first["session_id"]; got != "s-7" {
		t.Fatalf("first attempt session_id = %v, want the injection", got)
	}
	if got := second["session_id"]; got != "s-7" {
		t.Fatalf("replayed session_id = %v, want the recorded injection on the retry attempt", got)
	}
}

// Given an update-returning AfterAgent middleware whose update would leak a
// message into the conversation,
// When Invoke completes normally,
// Then the hook fired exactly once with the terminal state and its update
// is discarded — woca rebuilds state per run, there is nothing to write
// back — so the leak never reaches the transcript.
func TestAfterAgentUpdateIsDiscardedOnCompletion(t *testing.T) {
	afterCount := 0
	after := &afterAgentUpdateMiddleware{count: &afterCount, update: map[string]any{
		"messages": []messages.Message{messages.Human("after leak")},
	}}
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("done"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{after},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-after-normal")
	if err != nil {
		t.Fatal(err)
	}
	if afterCount != 1 {
		t.Fatalf("after hook count = %d, want 1", afterCount)
	}
	for _, m := range out {
		if m.Content == "after leak" {
			t.Fatal("the after update must be discarded, not written into the transcript")
		}
	}
	if len(MessagesFrom(after.saw)) == 0 {
		t.Fatalf("after state = %+v, want the terminal snapshot (messages present)", after.saw)
	}
}

// Given an agent whose model fails mid-run and one whose after hook itself
// fails,
// When Invoke runs each,
// Then the errored run still fires the after hook once (an error result is
// a terminal state too — the cleanup slot must not be skipped on failure),
// and the failing hook's error is logged, never fatal: the run's own
// result stands.
func TestAfterAgentFiresOnErroredRunsAndItsErrorIsNotFatal(t *testing.T) {
	errCount := 0
	a, err := New(Config{
		Model: language.NewFakeChatModel(
			language.WithResponses(messages.AI("unreachable")),
			language.WithInvokeError(errors.New("model boom")),
			language.WithStreamError(errors.New("model boom")),
		),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{&afterAgentCleanupMiddleware{count: &errCount}},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-after-error"); err == nil {
		t.Fatal("want the model error surfaced")
	}
	if errCount != 1 {
		t.Fatalf("after hook count on the errored run = %d, want 1", errCount)
	}

	failCount := 0
	b, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("kept"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{&afterAgentCleanupMiddleware{count: &failCount, err: errors.New("cleanup boom")}},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Invoke(t.Context(), []messages.Message{messages.Human("hi")}, "t-after-fail")
	if err != nil {
		t.Fatalf("a failing after hook must not fail the run: %v", err)
	}
	if failCount != 1 || out[len(out)-1].Content != "kept" {
		t.Fatalf("after count = %d, reply = %+v, want the hook run once and the run's result intact", failCount, out[len(out)-1])
	}
}

// Given a default-mode agent whose model first calls Write (a permission
// interrupt) and middleware counting both run hooks,
// When Invoke parks at the interrupt and Resume answers it,
// Then BeforeAgent ran exactly once across the interrupt→resume (its state
// injections are already in the checkpointed history — the once-flag rides
// the invocation), while AfterAgent fired at the pause AND at the resumed
// completion — each invocation's own terminal state.
func TestResumeDoesNotRerunBeforeAgent(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "w1", Name: "Write", Args: map[string]any{"file_path": "x.txt", "content": "hi"}},
			}},
			messages.AI("done"),
		),
	)
	var order []string
	afterCount := 0
	a, err := New(Config{
		Model:    model,
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			&beforeAgentMiddleware{name: "b", order: &order, update: map[string]any{"session_id": "s-1"}},
			&afterAgentCleanupMiddleware{count: &afterCount},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Invoke(t.Context(), []messages.Message{messages.Human("write a file")}, "t-resume-hooks")
	interruptFromError(t, err) // parks at the Write approval
	if got := len(order); got != 1 {
		t.Fatalf("before hook count after the pause = %d, want 1", got)
	}
	if afterCount != 1 {
		t.Fatalf("after hook count after the pause = %d, want 1 (a pause is its invocation's terminal state)", afterCount)
	}
	out, err := a.Resume(t.Context(), "t-resume-hooks", "y")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(order); got != 1 {
		t.Fatalf("before hook count after resume = %d, want still 1 (resume never re-runs BeforeAgent)", got)
	}
	if afterCount != 2 {
		t.Fatalf("after hook count after resume = %d, want 2 (the resumed invocation fired its own)", afterCount)
	}
	if out[len(out)-1].Content != "done" {
		t.Fatalf("resumed final = %+v, want the scripted reply", out[len(out)-1])
	}
}

// Given a stack with all three hook families — BeforeAgent, WrapModelCall,
// AfterAgent — and a model script of one tool round then a final reply,
// When Invoke runs,
// Then before runs once, wrap runs per model call (twice), after runs once:
// the run-scoped once-hooks and the per-call wraps compose.
func TestRunHooksComposeWithTheWrapFamilies(t *testing.T) {
	model := language.NewFakeChatModel(
		language.WithCapabilities(language.ChatModelCapabilities{ToolCalling: true}),
		language.WithResponses(
			messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
				{ID: "r1", Name: "Read", Args: map[string]any{"file_path": "missing.txt"}},
			}},
			messages.AI("settled"),
		),
	)
	var order []string
	afterCount := 0
	a, err := New(Config{
		Model:    model,
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			&beforeAgentMiddleware{name: "before", order: &order},
			&recordingMiddleware{name: "wrap", order: &order},
			&afterAgentCleanupMiddleware{count: &afterCount},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.Invoke(t.Context(), []messages.Message{messages.Human("go")}, "t-compose")
	if err != nil {
		t.Fatal(err)
	}
	if want := "before,wrap,wrap"; strings.Join(order, ",") != want {
		t.Fatalf("trace = %v, want [%s] (before once, wrap per model call)", order, want)
	}
	if afterCount != 1 {
		t.Fatalf("after count = %d, want 1", afterCount)
	}
	if out[len(out)-1].Content != "settled" {
		t.Fatalf("final = %+v, want the second round's reply", out[len(out)-1])
	}
}

// Given the run hooks on the streaming path,
// When Stream runs and the chunk stream drains,
// Then BeforeAgent ran once ahead of the first model call and AfterAgent
// ran once when the stream ended.
func TestRunHooksFireOnTheStreamingPath(t *testing.T) {
	var order []string
	afterCount := 0
	a, err := New(Config{
		Model:    newStreamingModel(t, messages.AI("streamed")),
		Registry: tools.NewRegistry(t.TempDir()),
		Middlewares: []any{
			&beforeAgentMiddleware{name: "before", order: &order},
			&recordingMiddleware{name: "wrap", order: &order},
			&afterAgentCleanupMiddleware{count: &afterCount},
		},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range a.Stream(t.Context(), []messages.Message{messages.Human("hi")}, "t-stream-hooks") {
	}
	if want := "before,wrap"; strings.Join(order, ",") != want {
		t.Fatalf("trace = %v, want [%s]", order, want)
	}
	if afterCount != 1 {
		t.Fatalf("after count = %d, want 1 (fired at the drained stream's end)", afterCount)
	}
}

// Given a parent agent whose only middleware implements the run-scoped
// hooks (BeforeAgent/AfterAgent),
// When a subagent is built,
// Then the child keeps the stack (middlewareOf recognizes the run hooks;
// the shared-stack inheritance is automatic) — so the child's own
// invocations fire them.
func TestSubagentsInheritTheRunHooks(t *testing.T) {
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("ok"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{&beforeAgentMiddleware{name: "b", order: &[]string{}}, &afterAgentCleanupMiddleware{count: new(int)}},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !a.hasRunHooks() {
		t.Fatal("middlewareOf must keep run-hook-only middleware on the stack")
	}
	child, err := a.newSubagent(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !child.hasRunHooks() {
		t.Fatal("the subagent must inherit the run-hook middleware stack")
	}
}

// afterModelHook records what AfterModel sees.
type afterModelHook struct {
	seen []string
}

func (h *afterModelHook) BeforeModel(ctx context.Context, turn *ModelTurn) BeforeModelResult {
	return BeforeModelResult{}
}

func (h *afterModelHook) AfterModel(ctx context.Context, turn *ModelTurn, reply *ModelReply) *ModelReply {
	h.seen = append(h.seen, reply.Text)
	return nil
}

// Given an agent with both a deprecated ModelHook and a reply-rewriting
// WrapModelCall middleware installed,
// When one model round runs,
// Then AfterModel still fires — on the post-middleware result — so
// installing the middleware plane cannot silently disable the legacy
// hook surface.
func TestAfterModelStillRunsUnderAMiddlewareChain(t *testing.T) {
	hook := &afterModelHook{}
	a, err := New(Config{
		Model:          language.NewFakeChatModel(language.WithResponses(messages.AI("raw reply"))),
		Registry:       tools.NewRegistry(t.TempDir()),
		Middlewares:    []any{&recordingMiddleware{name: "A", order: &[]string{}, rewrite: "rewritten"}},
		ModelHooks:     []ModelHook{hook},
		SystemPrompt:   "test",
		PermissionMode: config.ModeBypass,
	})
	if err != nil {
		t.Fatal(err)
	}
	deltas, final := pumpStreamDeltas(t, a)
	if final != "rewritten" {
		t.Fatalf("reply = %q, want the middleware rewrite", final)
	}
	if strings.Join(deltas, "|") != "rewritten" {
		t.Fatalf("emitted = %q, want the held rewritten reply", deltas)
	}
	if len(hook.seen) != 1 || hook.seen[0] != "rewritten" {
		t.Fatalf("AfterModel saw %v, want the post-middleware result once", hook.seen)
	}
}
