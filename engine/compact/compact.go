// Package compact implements auto-compaction: when a conversation
// approaches the context budget, older messages are summarized and replaced by
// a summary message, keeping the recent tail intact.

package compact

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/tokens"
)

// SummaryWriter summarizes a batch of messages into prose, focusing on
// instructions when it is non-empty (the manual /compact command's free-text
// directive; the automatic paths never carry one). Injectable for tests; in
// production it uses a cheap model.
type SummaryWriter func(ctx context.Context, msgs []messages.Message, instructions string) (string, error)

// EstimateTokens approximates the token count of a message list using the
// word/punctuation/CJK heuristic from the tokens package.
func EstimateTokens(msgs []messages.Message) int {
	return tokens.Estimate(msgs)
}

func estimateMessage(m messages.Message) int {
	n := tokens.EstimateText(m.Content)
	for _, tc := range m.ToolCalls {
		n += tokens.EstimateText(tc.Name)
		if raw, err := json.Marshal(tc.Args); err == nil {
			n += tokens.EstimateText(string(raw))
		}
	}
	if n < 1 {
		return 1
	}
	return n
}

// Compact summarizes the older messages when the list exceeds maxTokens,
// preserving the leading system message and the recent tail. When no
// compaction is needed, the input is returned unchanged.
func Compact(ctx context.Context, msgs []messages.Message, maxTokens int, write SummaryWriter) ([]messages.Message, error) {
	if write == nil {
		return msgs, fmt.Errorf("compact: SummaryWriter is required")
	}
	if len(msgs) == 0 || EstimateTokens(msgs) <= maxTokens {
		return msgs, nil
	}
	return summarizeAhead(ctx, msgs, budgetCut(msgs, max(maxTokens/2, 1)), nil, "", write)
}

// CompactKeepingLastTurn is the manual compaction rule (/compact): it
// summarizes everything ahead of the turn holding the most recent assistant
// reply, however small the conversation is, and keeps that turn verbatim —
// the one a follow-up refers to. instructions is the command's optional
// free-text focus directive ("" for the bare form), passed through to the
// SummaryWriter. keep caps that turn in tokens (the Compact tail budget); a
// turn over it shrinks to the budget instead, its older tool results
// snipped as in auto-compaction. keep <= 0 caps nothing. A conversation with
// nothing ahead of that turn comes back unchanged.
func CompactKeepingLastTurn(ctx context.Context, msgs []messages.Message, keep int, instructions string, write SummaryWriter) ([]messages.Message, error) {
	if write == nil {
		return msgs, fmt.Errorf("compact: SummaryWriter is required")
	}
	turn := lastReplyTurn(msgs)
	if turn < 0 {
		return msgs, nil
	}
	if keep > 0 && EstimateTokens(msgs[turn:]) > keep {
		trimmed := Microcompact(Snip(msgs, keep*4), 10, 2000)
		return summarizeAhead(ctx, trimmed, budgetCut(trimmed, keep), nil, instructions, write)
	}
	// The kept turn stays verbatim. Only the summarized part loses its
	// oversized tool results, which would do nothing but inflate the
	// summarizer's input.
	return summarizeAhead(ctx, msgs, turn, Microcompact(msgs[:turn], 0, 2000), instructions, write)
}

// lastReplyTurn returns the index of the user message that opened the turn
// of the most recent assistant reply, or -1 when there is none. What the
// harness appended after that reply — a stop notice, a prompt waiting for
// its run — belongs to the turn.
func lastReplyTurn(msgs []messages.Message) int {
	last := -1
	for i, m := range msgs {
		if m.Role == messages.RoleAI {
			last = i
		}
	}
	for i := last - 1; i >= 0; i-- {
		if msgs[i].Role == messages.RoleHuman {
			return i
		}
	}
	return -1
}

// budgetCut returns the lowest index whose messages, through the end, fit
// keep tokens. The last message always stays, and the tail opens at a
// tool-call boundary.
func budgetCut(msgs []messages.Message, keep int) int {
	cut := len(msgs)
	used := estimateMessage(msgs[len(msgs)-1])
	for i := len(msgs) - 2; i >= 0; i-- {
		t := estimateMessage(msgs[i])
		if used+t > keep {
			break
		}
		used += t
		cut = i
	}
	// Always keep the last message, even when it alone exceeds the budget —
	// summarizing it away would discard the user's current prompt.
	if cut > len(msgs)-1 {
		cut = len(msgs) - 1
	}
	return alignCut(msgs, cut)
}

// summarizeAhead replaces msgs[:cut] with one summary, keeping the leading
// system message and msgs[cut:]. input is what the summarizer reads (nil:
// the summarized part itself) — it may be a trimmed copy of that part, in
// which case the kept messages stay the originals. instructions is the
// caller's focus directive, handed to the SummaryWriter as-is.
func summarizeAhead(ctx context.Context, msgs []messages.Message, cut int, input []messages.Message, instructions string, write SummaryWriter) ([]messages.Message, error) {
	if cut <= 0 {
		return msgs, nil
	}
	head := msgs[:cut]

	// Preserve a leading system message (the system prompt) at the front.
	var prefix []messages.Message
	if head[0].Role == messages.RoleSystem {
		prefix = []messages.Message{head[0]}
		head = head[1:]
	}
	if len(head) == 0 {
		return msgs, nil
	}
	if input == nil {
		input = head
	} else {
		input = input[len(input)-len(head):]
	}

	summary, err := write(ctx, input, instructions)
	if err != nil {
		return msgs, err
	}
	if strings.TrimSpace(summary) == "" {
		// An empty summary would replace the head with nothing.
		return msgs, fmt.Errorf("compact: the summarizer returned an empty summary")
	}

	out := make([]messages.Message, 0, len(prefix)+1+len(msgs)-cut)
	out = append(out, prefix...)
	out = append(out, messages.System(summaryPrefix(strings.TrimSpace(summary))))
	return append(out, msgs[cut:]...), nil
}

// summaryMarker opens every compaction summary Compact writes. It is what
// tells a summary apart from an assembled system prompt when a transcript is
// persisted (StripSystemPrompts).
const summaryMarker = "<summary of earlier conversation>"

// summaryFraming tells the continuation turn how to consume the summary:
// continue from it rather than start over, and honor its done/unverified
// marks. It rides under the marker (IsSummary keys on the marker alone) and
// SummaryBody strips it back off.
const summaryFraming = "The conversation so far has been compacted to free context. Use what follows to continue your train of thought rather than starting over: do not redo work it reports as done or re-run checks it reports as passed, and re-check anything it marks unverified before relying on it."

func summaryPrefix(summary string) string {
	return summaryMarker + "\n" + summaryFraming + "\n\n" + summary
}

// IsSummary reports whether m is a compaction summary — the message Compact
// puts in place of the history it summarized.
func IsSummary(m messages.Message) bool {
	return m.Role == messages.RoleSystem && strings.HasPrefix(m.Content, summaryMarker)
}

// SummaryCount returns how many compaction summaries msgs holds. A
// summarization adds exactly one, which is how a caller tells it apart from
// the lossless snipping that may precede it.
func SummaryCount(msgs []messages.Message) int {
	n := 0
	for _, m := range msgs {
		if IsSummary(m) {
			n++
		}
	}
	return n
}

// SummaryBody returns a summary's text without its marker line and handoff
// framing — the summarizer's prose alone. Summaries persisted before the
// framing existed carry none; the strip is conditional.
func SummaryBody(content string) string {
	body := strings.TrimPrefix(content, summaryMarker)
	body = strings.TrimPrefix(body, "\n"+summaryFraming)
	return strings.TrimSpace(body)
}

// StripSystemPrompts removes the assembled system prompts from a transcript
// so it can be persisted as turn history. Compaction summaries are history,
// not prompt: they stay, or the summarized messages would be lost with
// nothing standing in for them.
func StripSystemPrompts(msgs []messages.Message) []messages.Message {
	out := make([]messages.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == messages.RoleSystem && !IsSummary(m) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// alignCut moves a candidate cut index onto a boundary the model context
// may open with. First choice is a turn boundary: a cut on an assistant
// reply would leave the context opening with a reply to a question only the
// summary holds, so it moves ahead to the next user message (the budget cut
// never lands past the end, and the messages skipped into the summarized
// head only shrink the tail). With no user message ahead — the history ends
// inside a tool exchange — the tail must not open with tool results whose
// assistant tool-call message lands in the summarized head: providers reject
// a tool result that has no call. Such results are summarized with their
// call instead, and the tail opens at the next non-tool message; when the
// history ends in tool results, the call that issued them is kept in the
// tail. The result is 0 or less when no boundary leaves a non-empty head.
func alignCut(msgs []messages.Message, cut int) int {
	for j := cut; j < len(msgs); j++ {
		if msgs[j].Role == messages.RoleHuman {
			return j
		}
	}
	if msgs[cut].Role != messages.RoleTool {
		return cut
	}
	for j := cut + 1; j < len(msgs); j++ {
		if msgs[j].Role != messages.RoleTool {
			return j
		}
	}
	for cut > 0 && msgs[cut-1].Role == messages.RoleTool {
		cut--
	}
	return cut - 1
}

// Microcompact replaces tool-result messages older than the most recent
// keepRecent with a placeholder once their content exceeds maxChars. It never
// touches non-tool messages and returns a new slice (inputs are not mutated).
func Microcompact(msgs []messages.Message, keepRecent, maxChars int) []messages.Message {
	out := append([]messages.Message(nil), msgs...)
	var toolIdx []int
	for i, m := range out {
		if m.Role == messages.RoleTool {
			toolIdx = append(toolIdx, i)
		}
	}
	skip := max(len(toolIdx)-keepRecent, 0)
	for i := range skip {
		idx := toolIdx[i]
		if len(out[idx].Content) > maxChars {
			out[idx].Content = "[truncated tool result]"
			out[idx].ContentBlocks = nil
		}
	}
	return out
}

// Snip trims the total character budget of tool-result messages, keeping the
// newest ones and replacing older ones with a placeholder. It never drops
// non-tool messages and returns a new slice.
func Snip(msgs []messages.Message, maxChars int) []messages.Message {
	out := append([]messages.Message(nil), msgs...)
	used := 0
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].Role != messages.RoleTool {
			continue
		}
		if used+len(out[i].Content) > maxChars {
			out[i].Content = "[omitted tool result]"
			out[i].ContentBlocks = nil
			continue
		}
		used += len(out[i].Content)
	}
	return out
}
