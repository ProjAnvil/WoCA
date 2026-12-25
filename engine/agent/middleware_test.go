package agent

// Middleware-plane tests: the fork-vocabulary stack (WrapModelCall /
// WrapToolCall / WrapModelStreamHook / StateSchemaContributor /
// ToolProvider) executed by the woca graph's own nodes. Every case pins a
// ruling from the design: nesting order, request construction, response
// rewriting, command application, fail-fast on unsupported keys,
// permission orthogonality, and subagent inheritance.

import (
	"context"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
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
		func(ctx context.Context, msgs []messages.Message) (messages.Message, error) {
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
		func(ctx context.Context, msgs []messages.Message) (messages.Message, error) {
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
		func(ctx context.Context, msgs []messages.Message) (messages.Message, error) {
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
		if err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("command key %q = %v, want the unsupported error", key, err)
		}
	}
}

// Given an agent with no model middleware,
// When the model node path picks,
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
// Then the child carries the same middleware stack (and the model wrappers
// the old seam dropped) — interception does not stop at the Task boundary.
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
