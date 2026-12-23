package engine

import (
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// Given an assistant message carrying content and a tool call,
// When messageFrom projects it, Then the role becomes "assistant", the
// content carries over, and the tool call keeps its name and args.
func TestMessageFromAssistantWithToolCalls(t *testing.T) {
	m := messages.Message{
		Role:    messages.RoleAI,
		Content: "thinking",
		ToolCalls: []messages.ToolCall{
			{ID: "tc1", Name: "Bash", Args: map[string]any{"command": "ls"}},
		},
	}
	got := messageFrom(m)
	if got == nil || got.Role != "assistant" || got.Content != "thinking" {
		t.Fatalf("unexpected message: %+v", got)
	}
	if len(got.ToolCalls) != 1 || got.ToolCalls[0].Name != "Bash" || got.ToolCalls[0].Args["command"] != "ls" {
		t.Fatalf("tool calls mismatch: %+v", got.ToolCalls)
	}
}
