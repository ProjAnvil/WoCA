package compact

import (
	"context"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
)

// Given a small non-empty message list, When EstimateTokens runs,
// Then it returns a positive estimate.
func TestEstimateTokens(t *testing.T) {
	msgs := []messages.Message{
		messages.Human("hello world this is a test"),
		messages.AI("response"),
	}
	if got := EstimateTokens(msgs); got <= 0 {
		t.Fatalf("estimate = %d", got)
	}
}

// Given messages under the budget, When Compact runs, Then the summarizer
// is never called and the messages pass through unchanged.
func TestCompactBelowThresholdNoop(t *testing.T) {
	msgs := []messages.Message{messages.Human("hi"), messages.AI("hello")}
	out, err := Compact(t.Context(), msgs, 1000, func(ctx context.Context, msgs []messages.Message, _ string) (string, error) {
		t.Fatal("summarizer should not be called")
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("expected unchanged, got %d messages", len(out))
	}
}

// Given a long history with a system prompt and a recent tail, When
// Compact exceeds the budget, Then the summarizer receives only old
// human/AI messages, and the output keeps the system prompt first,
// inserts the summary second, and preserves the recent tail verbatim.
func TestCompactSummarizesHead(t *testing.T) {
	var msgs []messages.Message
	msgs = append(msgs, messages.System("system prompt"))
	for range 50 {
		msgs = append(msgs, messages.Human("old message number "+strings.Repeat("x", 100)))
		msgs = append(msgs, messages.AI("old reply "+strings.Repeat("y", 100)))
	}
	// A short recent tail that we want to keep verbatim.
	msgs = append(msgs, messages.Human("recent question"), messages.AI("recent answer"))

	called := false
	out, err := Compact(t.Context(), msgs, 100,
		func(ctx context.Context, head []messages.Message, _ string) (string, error) {
			called = true
			if head[0].Role != messages.RoleHuman {
				t.Fatalf("head should start with old messages, got %v", head[0].Role)
			}
			return "summarized head", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("summarizer should have been called")
	}
	if out[0].Role != messages.RoleSystem || out[0].Content != "system prompt" {
		t.Fatalf("first message should preserve system prompt: %+v", out[0])
	}
	if out[1].Role != messages.RoleSystem || !strings.Contains(out[1].Content, "summarized head") {
		t.Fatalf("second message should be the summary: %+v", out[1])
	}
	if out[len(out)-1].Content != "recent answer" {
		t.Fatalf("tail should be preserved: %+v", out[len(out)-1])
	}
}

// Given tool results before the keep-recent boundary, When Microcompact
// runs, Then old oversized results are replaced with a placeholder,
// the recent one is kept, and the input slice is not mutated.
func TestMicrocompactTruncatesOldToolResults(t *testing.T) {
	msgs := []messages.Message{
		messages.Human("go"),
		messages.Tool("1", strings.Repeat("x", 500)), // old, large
		messages.Tool("2", strings.Repeat("y", 500)), // old, large
		messages.Tool("3", "small recent"),           // recent, kept
	}
	out := Microcompact(msgs, 1, 200)
	if out[1].Content != "[truncated tool result]" {
		t.Fatalf("old tool result not truncated: %q", out[1].Content)
	}
	if out[2].Content != "[truncated tool result]" {
		t.Fatalf("old tool result not truncated: %q", out[2].Content)
	}
	if out[3].Content != "small recent" {
		t.Fatalf("recent tool result should be kept: %q", out[3].Content)
	}
	// Inputs not mutated.
	if msgs[1].Content == "[truncated tool result]" {
		t.Fatal("input was mutated")
	}
}

// Given tool results over the char budget, When Snip runs, Then the
// oldest oversized result is omitted with a placeholder, the newest is
// kept, and non-tool messages are untouched.
func TestSnipKeepsNewestWithinBudget(t *testing.T) {
	msgs := []messages.Message{
		messages.Tool("1", strings.Repeat("a", 100)), // old, exceeds budget
		messages.Tool("2", "newest"),                 // newest, kept
		messages.Human("after"),
	}
	out := Snip(msgs, 10)
	if out[0].Content != "[omitted tool result]" {
		t.Fatalf("old tool result should be omitted: %q", out[0].Content)
	}
	if out[1].Content != "newest" {
		t.Fatalf("newest tool result should be kept: %q", out[1].Content)
	}
	if out[2].Role != messages.RoleHuman {
		t.Fatalf("non-tool message should be untouched: %+v", out[2])
	}
}

// Given a nil summarizer, a tiny input, and an empty input, When Compact
// runs, Then a nil summarizer errors while small and empty inputs pass
// through without summarizing.
func TestCompactNilWriterAndSmallInput(t *testing.T) {
	if _, err := Compact(t.Context(), nil, 10, nil); err == nil {
		t.Fatal("expected nil-writer error")
	}
	msgs := []messages.Message{messages.Human("hi")}
	got, err := Compact(t.Context(), msgs, 100, func(ctx context.Context, msgs []messages.Message, _ string) (string, error) {
		return "earlier conversation summarized", nil
	})
	if err != nil || len(got) != 1 {
		t.Fatalf("small input = %+v %v", got, err)
	}
	// Empty input passes through.
	got, err = Compact(t.Context(), nil, 0, func(ctx context.Context, msgs []messages.Message, _ string) (string, error) {
		return "x", nil
	})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty input = %+v %v", got, err)
	}
}

// Given enough messages to exceed a tiny budget, When Compact runs,
// Then the head is replaced by the summary, and a failing summarizer
// surfaces its error.
func TestCompactSummarizesOldMessages(t *testing.T) {
	// Enough messages to exceed a tiny budget.
	var msgs []messages.Message
	for range 30 {
		msgs = append(msgs, messages.Human(strings.Repeat("word ", 20)))
	}
	out, err := Compact(t.Context(), msgs, 10, func(ctx context.Context, msgs []messages.Message, _ string) (string, error) {
		return "earlier conversation summarized", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) >= len(msgs) {
		t.Fatalf("no compaction: %d messages", len(out))
	}
	if !strings.Contains(out[0].Content, "summarized") {
		t.Fatalf("head = %q", out[0].Content)
	}
	// A failing summarizer surfaces the error.
	if _, err := Compact(t.Context(), msgs, 10, func(ctx context.Context, msgs []messages.Message, _ string) (string, error) {
		return "", context.Canceled
	}); err == nil {
		t.Fatal("expected summarizer error")
	}
}

// Given a budget cut landing on a tool result whose oversized assistant
// tool-call cannot be kept, When Compact aligns the cut, Then the tool
// result is summarized together with its call and the tail opens at the
// next non-tool message.
func TestCompactCutKeepsToolResultsWithTheirCall(t *testing.T) {
	// The budget cut lands on a tool result whose assistant tool-call
	// message is too large to keep: the pair must be summarized together.
	bigCall := messages.Message{
		Role:      messages.RoleAI,
		ToolCalls: []messages.ToolCall{{ID: "t1", Name: "Read", Args: map[string]any{"file_path": strings.Repeat("word ", 200)}}},
	}
	msgs := []messages.Message{
		messages.Human("an old question"),
		bigCall,
		messages.Tool("t1", "ok"),
		messages.AI("done"),
	}
	var head []messages.Message
	out, err := Compact(t.Context(), msgs, 120, func(ctx context.Context, got []messages.Message, _ string) (string, error) {
		head = got
		return "summarized head", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(head) != 3 || head[2].Role != messages.RoleTool {
		t.Fatalf("the tool result must be summarized with its call, head = %+v", head)
	}
	if len(out) != 2 || out[1].Content != "done" {
		t.Fatalf("tail must open at the next non-tool message: %+v", out)
	}
}

// Given a budget cut landing on an assistant reply, When Compact aligns
// the cut, Then the reply is summarized with its turn and the tail opens
// with the next user message, never a reply whose question only the
// summary holds.
func TestCompactCutMovesToTheNextUserMessage(t *testing.T) {
	// The budget cut lands on an assistant reply: the context must not open
	// with a reply whose question only the summary holds. The cut moves on
	// to the next user message, which summarizes the reply with its turn.
	msgs := []messages.Message{
		messages.Human("first question " + strings.Repeat("word ", 150)),
		messages.AI("first reply"),
		messages.Human("second question"),
	}
	var head []messages.Message
	out, err := Compact(t.Context(), msgs, 120, func(ctx context.Context, got []messages.Message, _ string) (string, error) {
		head = got
		return "summarized head", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(head) != 2 || head[1].Role != messages.RoleAI {
		t.Fatalf("the reply must be summarized with its turn, head = %+v", head)
	}
	if len(out) != 2 || out[1].Role != messages.RoleHuman || out[1].Content != "second question" {
		t.Fatalf("the tail must open with the next user message: %+v", out)
	}
}

// Given a history ending in tool results whose budget cut would split
// them from their call, When Compact aligns the cut, Then the tail opens
// with the assistant call that issued the trailing results.
func TestCompactCutKeepsTheCallWhenHistoryEndsInToolResults(t *testing.T) {
	call := messages.Message{
		Role: messages.RoleAI,
		ToolCalls: []messages.ToolCall{
			{ID: "t1", Name: "Read", Args: map[string]any{"file_path": strings.Repeat("word ", 200)}},
			{ID: "t2", Name: "Read", Args: map[string]any{"file_path": "b"}},
		},
	}
	msgs := []messages.Message{
		messages.Human("an old question"),
		call,
		messages.Tool("t1", "ok"),
		messages.Tool("t2", "ok"),
	}
	out, err := Compact(t.Context(), msgs, 120, func(ctx context.Context, got []messages.Message, _ string) (string, error) {
		return "summarized head", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || out[1].Role != messages.RoleAI || out[2].Role != messages.RoleTool || out[3].Role != messages.RoleTool {
		t.Fatalf("the tail must open with the call that issued the trailing results: %+v", out)
	}
}

// Given a cut landing on a tool result and one landing elsewhere, When
// alignCut adjusts it, Then a tool-result cut is pushed back to the
// boundary (zero for an all-tool history) and a non-tool cut is left alone.
func TestAlignCut(t *testing.T) {
	tools := []messages.Message{messages.Tool("t1", "a"), messages.Tool("t2", "b")}
	if got := alignCut(tools, 0); got > 0 {
		t.Fatalf("a history of only tool results has no boundary, got %d", got)
	}
	// A cut that is not on a tool result is left alone.
	msgs := []messages.Message{messages.Human("q"), messages.AI("a")}
	if got := alignCut(msgs, 1); got != 1 {
		t.Fatalf("alignCut = %d", got)
	}
}

// Given a three-turn history and budget 0, When CompactKeepingLastTurn
// runs, Then the turns ahead of the latest are summarized and the latest
// question/answer stay verbatim behind the summary.
func TestCompactKeepingLastTurn(t *testing.T) {
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
		messages.Human("third question"), messages.AI("third answer"),
	}
	var summarized []messages.Message
	out, err := CompactKeepingLastTurn(t.Context(), history, 0, "", func(ctx context.Context, head []messages.Message, _ string) (string, error) {
		summarized = head
		return "earlier turns", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// However small the conversation is, the turns ahead of the latest go.
	if len(summarized) != 4 || summarized[3].Content != "second answer" {
		t.Fatalf("summarized = %+v", summarized)
	}
	if len(out) != 3 || !IsSummary(out[0]) || out[1].Content != "third question" || out[2].Content != "third answer" {
		t.Fatalf("the latest turn must stay verbatim: %+v", out)
	}
}

// Given a history and a compaction carrying instructions,
// When the manual and the automatic rules each run their SummaryWriter,
// Then the manual rule forwards the instructions verbatim and the
// automatic rule passes none.
func TestCompactInstructionsReachTheWriterOnTheManualPathOnly(t *testing.T) {
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"),
	}
	var got []string
	writer := func(_ context.Context, _ []messages.Message, instructions string) (string, error) {
		got = append(got, instructions)
		return "earlier turns", nil
	}
	if _, err := CompactKeepingLastTurn(t.Context(), history, 0, "keep the decisions", writer); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "keep the decisions" {
		t.Fatalf("manual compaction instructions = %v", got)
	}

	// An over-limit history drives the automatic rule; it carries none.
	over := make([]messages.Message, 0, 20)
	for range 20 {
		over = append(over, messages.Human(strings.Repeat("word ", 30)))
	}
	if _, err := Compact(t.Context(), over, 10, writer); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1] != "" {
		t.Fatalf("automatic compaction instructions = %v", got)
	}
}

// Given a history whose only turn has nothing ahead of it, When
// CompactKeepingLastTurn runs, Then the summarizer is never called and
// the conversation stays intact.
func TestCompactKeepingLastTurnSingleTurnIsNoop(t *testing.T) {
	history := []messages.Message{messages.Human("only question"), messages.AI("only answer"), messages.Human("pending question")}
	out, err := CompactKeepingLastTurn(t.Context(), history, 0, "", func(ctx context.Context, head []messages.Message, _ string) (string, error) {
		t.Fatalf("nothing is ahead of the only turn, summarized %+v", head)
		return "", nil
	})
	if err != nil || len(out) != 3 || out[0].Content != "only question" {
		t.Fatalf("a single-turn conversation must stay: %+v %v", out, err)
	}
}

// Given a stop notice following the latest reply, When
// CompactKeepingLastTurn runs, Then what follows the reply (a stop
// notice, a prompt waiting for its run) stays with its turn.
func TestCompactKeepingLastTurnKeepsWhatFollowsTheReply(t *testing.T) {
	notice := messages.Human(`<run-stopped run="run-1" reason="user_stop"/>`)
	history := []messages.Message{
		messages.Human("first question"), messages.AI("first answer"),
		messages.Human("second question"), messages.AI("second answer"), notice,
	}
	out, err := CompactKeepingLastTurn(t.Context(), history, 0, "", func(ctx context.Context, head []messages.Message, _ string) (string, error) {
		return "earlier turns", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || out[3].Content != notice.Content {
		t.Fatalf("the notice must stay with its turn: %+v", out)
	}
}

// Given oversized tool results in both the summarized head and the kept
// turn, When CompactKeepingLastTurn runs, Then only the summarized part
// truncates its tool results and the kept turn's stay verbatim.
func TestCompactKeepingLastTurnTrimsOnlyTheSummarizedPart(t *testing.T) {
	big := strings.Repeat("x", 5000)
	call := messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{{ID: "t1", Name: "Read", Args: map[string]any{"file_path": "a"}}}}
	history := []messages.Message{
		messages.Human("first question"), call, messages.Tool("t1", big), messages.AI("first answer"),
		messages.Human("second question"), call, messages.Tool("t1", big), messages.AI("second answer"),
	}
	var summarized []messages.Message
	out, err := CompactKeepingLastTurn(t.Context(), history, 0, "", func(ctx context.Context, head []messages.Message, _ string) (string, error) {
		summarized = head
		return "earlier turns", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if summarized[2].Content != "[truncated tool result]" {
		t.Fatalf("the summarizer need not read an oversized old tool result: %q", summarized[2].Content)
	}
	if len(out) != 5 || out[3].Content != big {
		t.Fatalf("the kept turn's tool result must stay verbatim: %+v", out)
	}
}

// Given a latest turn over the cap, When CompactKeepingLastTurn runs
// with a small budget, Then the turn shrinks to the budget on a
// tool-call boundary.
func TestCompactKeepingLastTurnOverCapShrinksToBudget(t *testing.T) {
	bigCall := messages.Message{
		Role:      messages.RoleAI,
		ToolCalls: []messages.ToolCall{{ID: "t1", Name: "Read", Args: map[string]any{"file_path": strings.Repeat("word ", 200)}}},
	}
	history := []messages.Message{
		messages.Human("first question"),
		messages.Human("second question"), bigCall, messages.Tool("t1", "ok"), messages.AI("done"),
	}
	out, err := CompactKeepingLastTurn(t.Context(), history, 120, "", func(ctx context.Context, head []messages.Message, _ string) (string, error) {
		return "earlier turns", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[1].Content != "done" {
		t.Fatalf("the turn over the cap must shrink to the budget: %+v", out)
	}
}

// Given a summarizer returning only whitespace, When Compact and
// CompactKeepingLastTurn run, Then both reject the empty summary and
// keep the history intact.
func TestCompactRejectsAnEmptySummary(t *testing.T) {
	msgs := []messages.Message{
		messages.Human("a fairly long first question about the codebase and its build system"),
		messages.AI("an equally long first answer explaining the build system in some detail"),
		messages.Human("second question"),
		messages.AI("second answer"),
	}
	for _, rule := range []struct {
		name string
		run  func(context.Context, []messages.Message, SummaryWriter) ([]messages.Message, error)
	}{
		{"auto", func(ctx context.Context, m []messages.Message, w SummaryWriter) ([]messages.Message, error) {
			return Compact(ctx, m, 10, w)
		}},
		{"manual", func(ctx context.Context, m []messages.Message, w SummaryWriter) ([]messages.Message, error) {
			return CompactKeepingLastTurn(ctx, m, 0, "", w)
		}},
	} {
		out, err := rule.run(t.Context(), msgs, func(ctx context.Context, head []messages.Message, _ string) (string, error) {
			return "  ", nil
		})
		// An empty summary would replace the summarized messages with nothing.
		if err == nil || len(out) != len(msgs) {
			t.Fatalf("%s: an empty summary must fail and keep the history, got %d messages, err %v", rule.name, len(out), err)
		}
	}
}

// Given a message list with a system prompt, a summary, and helper
// inputs, When StripSystemPrompts, IsSummary, and SummaryBody run,
// Then only the prompt is stripped (summaries and chat survive), only
// marked system messages count as summaries, and SummaryBody unwraps
// the summary text.
func TestStripSystemPromptsKeepsSummaries(t *testing.T) {
	summary := messages.System(summaryPrefix("the user asked about the build"))
	msgs := []messages.Message{
		messages.System("assembled system prompt"),
		messages.Human("question"),
		summary,
		messages.AI("answer"),
	}
	out := StripSystemPrompts(msgs)
	if len(out) != 3 || out[0].Role != messages.RoleHuman || out[1].Content != summary.Content || out[2].Role != messages.RoleAI {
		t.Fatalf("only the prompt must go: %+v", out)
	}
	if !IsSummary(summary) {
		t.Fatal("a summary must be recognized")
	}
	if IsSummary(msgs[0]) || IsSummary(messages.Human(summaryMarker)) {
		t.Fatal("a prompt or a non-system message is not a summary")
	}
	if got := SummaryBody(summary.Content); got != "the user asked about the build" {
		t.Fatalf("SummaryBody = %q", got)
	}
}

// Given a tool-call message and an empty message, When estimateMessage
// runs, Then tool calls contribute their names and serialized args and
// an empty message still counts as one token.
func TestEstimateMessageShapes(t *testing.T) {
	// Tool calls contribute their names and serialized args; empty messages
	// still count as one token.
	m := messages.Message{
		Role: messages.RoleAI,
		ToolCalls: []messages.ToolCall{
			{ID: "1", Name: "Read", Args: map[string]any{"file_path": "x.go"}},
		},
	}
	if got := estimateMessage(m); got <= 1 {
		t.Fatalf("tool-call estimate = %d", got)
	}
	if got := estimateMessage(messages.Message{}); got != 1 {
		t.Fatalf("empty estimate = %d", got)
	}
}
