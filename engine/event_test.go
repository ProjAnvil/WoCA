package engine

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
)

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
