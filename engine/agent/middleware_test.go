package agent

// Middleware-plane tests: the fork-vocabulary stack (WrapModelCall /
// WrapToolCall / StateSchemaContributor / ToolProvider) executed by the
// woca graph's own nodes. Every case pins a ruling from the design:
// nesting order, request construction, response rewriting, command
// application, fail-fast on unsupported keys, permission orthogonality,
// and subagent inheritance.

import (
	"context"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"
	"github.com/projanvil/langchain-golang/langgraph/channels"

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
