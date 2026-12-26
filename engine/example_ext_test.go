package engine_test

// example_ext_test.go compiles the embedder-facing extension examples from
// the README's extensibility documentation — the snippets upstream apps
// copy must build against the real API surface.

import (
	"context"
	"fmt"
	"strings"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"
	"github.com/projanvil/langchain-golang/langchain/agents/middleware"

	"github.com/projanvil/woca/engine"
)

// 1. WrapModelCall: rewrite the reply and inject state.
type upperCase struct{}

func (upperCase) WrapModelCall(ctx context.Context, r middleware.ModelRequest,
	next middleware.ModelHandler) (middleware.ModelResponse, error) {
	resp, err := next(ctx, r)
	if err != nil {
		return resp, err
	}
	if len(resp.Result) > 0 {
		rewritten := resp.Result[0]
		rewritten.Content = strings.ToUpper(rewritten.Content)
		resp.Result = []messages.Message{rewritten}
	}
	return resp, nil
}

// 2. WrapToolCall: audit every tool call.
type toolAudit struct{ log *[]string }

func (t toolAudit) WrapToolCall(ctx context.Context, r middleware.ToolCallRequest,
	next middleware.ToolHandler) (messages.Message, error) {
	msg, err := next(ctx, r)
	*t.log = append(*t.log, fmt.Sprintf("%s(%v) -> %s", r.ToolCall.Name, r.ToolCall.Args, msg.Content))
	return msg, err
}

// 3. PromptTransformer: prepend project rules to every prompt.
type rulesInjector struct{}

func (rulesInjector) Name() string { return "rules" }
func (rulesInjector) TransformPrompt(ctx context.Context, prompt string) (string, error) {
	return "PROJECT RULES: all SQL must go through the review schema.\n\n" + prompt, nil
}

// 4. EventTransformer: redact secrets from every event consumers see.
type redactor struct{}

func (redactor) Name() string { return "redactor" }
func (redactor) TransformEvent(ctx context.Context, ev engine.RunEvent) []engine.RunEvent {
	if ev.Kind == engine.RunEventMessage && ev.Message != nil {
		msg := *ev.Message
		msg.Content = strings.ReplaceAll(msg.Content, "sk-secret", "sk-***")
		ev.Message = &msg
	}
	return []engine.RunEvent{ev}
}

// 5. ToolProvider + StateSchemaContributor in one middleware.
type checklist struct{}

func (checklist) ProvidedTools() []coretools.Tool { return nil } // a real implementation returns its tools
func (checklist) StateSchema() []middleware.StateField {
	return []middleware.StateField{{Name: "checklist_items"}}
}

func Example_extensionSurface() {
	var audit []string
	_, _ = engine.New(context.Background(),
		engine.WithMiddleware(upperCase{}, toolAudit{log: &audit}, checklist{}),
		engine.WithPlugins(rulesInjector{}, redactor{}),
	)
	// Output:
}
