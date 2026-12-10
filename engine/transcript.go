// Transcript conversion (spec §5.4): the public Message shape round-trips
// — Transcript() exports, WithTranscript/RunWithMessages re-seed. The
// public shape is lossy by design (no content blocks yet, delta lane
// aside); the conversion reconstructs the core message kinds.

package engine

import (
	"context"
	"fmt"

	"github.com/projanvil/langchain-golang/core/messages"
)

// InputMessage re-exports the core message type — every signature type
// is reachable through this package (the types.go alias policy).
type InputMessage = messages.Message

// messagesFromPublic reconstructs internal messages from the public
// shape: "assistant" → AI (content + tool calls), "user" with a
// ToolCallID → Tool result, "user" without → Human.
func messagesFromPublic(in []Message) []messages.Message {
	out := make([]messages.Message, 0, len(in))
	for _, m := range in {
		switch {
		case m.Role == "assistant" || m.Role == string(messages.RoleAI):
			ai := messages.AI(m.Content)
			for _, tc := range m.ToolCalls {
				ai.ToolCalls = append(ai.ToolCalls, messages.ToolCall{
					ID: tc.ID, Name: tc.Name, Args: tc.Args,
				})
			}
			out = append(out, ai)
		case m.ToolCallID != "":
			out = append(out, messages.Tool(m.ToolCallID, m.Content))
		case m.Role == "user" || m.Role == string(messages.RoleHuman):
			out = append(out, messages.Human(m.Content))
		default:
			// Unknown roles drop (the public shape never carries them).
		}
	}
	return out
}

// optionsOf wraps a fully-built Options as the option stream the
// constructors consume (the spec-bridge direction: structs in, options
// through).
func optionsOf(o Options) []Option {
	return []Option{func(t *Options) { *t = o }}
}

// RunWithMessages is the kbcli form: the host supplies the COMPLETE
// message slice — its own system message first (validated), then the
// conversation — and the engine's system-prompt insertion is replaced by
// the host's (the StaticPrompt seam). The returned session carries the
// slice as its opening history.
func RunWithMessages(ctx context.Context, msgs []InputMessage, opts ...Option) (*Session, error) {
	if len(msgs) == 0 || msgs[0].Role != messages.RoleSystem {
		return nil, fmt.Errorf("engine: RunWithMessages requires the host's system message as msgs[0], got %d messages", len(msgs))
	}
	system := msgs[0].Content
	var o Options
	for _, fn := range opts {
		fn(&o)
	}
	// The host's system wins over any prompt option the host also passed.
	o.Prompt = StaticPrompt(system)
	seed := make([]Message, 0, len(msgs)-1)
	for _, m := range msgs[1:] {
		seed = append(seed, *messageFrom(m))
	}
	o.SeedTranscript = messagesFromPublic(seed)
	return NewSession(ctx, optionsOf(o)...)
}
