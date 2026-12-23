package tui

import (
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/config"
)

// Given each blockKind value, When String runs, Then it returns the
// stable label for every kind.
func TestBlockKindString(t *testing.T) {
	cases := map[blockKind]string{
		blockUser:      "user",
		blockAssistant: "answer",
		blockReasoning: "reasoning",
		blockTool:      "tool",
		blockSystem:    "system",
	}
	for k, want := range cases {
		if got := k.String(); got != want {
			t.Fatalf("blockKind(%d).String() = %q, want %q", k, got, want)
		}
	}
}

// Given a model pushed past the block limit, When blocks are added, Then
// the list holds exactly blocksLimit entries with the oldest scrolled
// out.
func TestAddBlockTrimsToLimit(t *testing.T) {
	m := New(nil, nil, configStub())
	for i := range blocksLimit + 5 {
		m.addBlock(block{kind: blockUser, text: "b" + string(rune('a'+i%26))})
	}
	if len(m.blocks) != blocksLimit {
		t.Fatalf("blocks = %d, want the %d limit", len(m.blocks), blocksLimit)
	}
	if m.blocks[0].text != "bf" { // block i=5, the oldest five scrolled out
		t.Fatalf("oldest retained block = %q, want bf", m.blocks[0].text)
	}
}

// Given Edit-style, Write-style, and uncountable tool args, When
// diffStats runs, Then the diff pair counts added/removed lines, the
// content key counts added lines only, and uncountable args yield zero.
func TestDiffStats(t *testing.T) {
	added, removed := diffStats(map[string]any{
		"old_string": "a\nb",
		"new_string": "x\ny\nz",
	})
	if added != 3 || removed != 2 {
		t.Fatalf("diffStats = +%d −%d, want +3 −2", added, removed)
	}
	// Write-style args count content lines when the diff pair is absent.
	added, removed = diffStats(map[string]any{"content": "l1\nl2"})
	if added != 2 || removed != 0 {
		t.Fatalf("content diffStats = +%d −%d, want +2 −0", added, removed)
	}
	// Nothing countable.
	added, removed = diffStats(map[string]any{"command": "ls"})
	if added != 0 || removed != 0 {
		t.Fatalf("empty diffStats = +%d −%d", added, removed)
	}
}

// Given non-editing, editing, and count-free tool blocks, When
// reviewToolStats renders, Then Bash and empty Write carry no stats and
// an Edit pair shows its +/− counts.
func TestReviewToolStats(t *testing.T) {
	// Non-editing tools carry no stats.
	if s := reviewToolStats(&block{tool: "Bash"}); s != "" {
		t.Fatalf("Bash stats = %q", s)
	}
	// An edit pair renders +/− counts.
	s := reviewToolStats(&block{tool: "Edit", args: map[string]any{
		"old_string": "a", "new_string": "b\nc",
	}})
	if !strings.Contains(s, "+2") || !strings.Contains(s, "−1") {
		t.Fatalf("edit stats = %q", s)
	}
	// An edit with nothing countable renders nothing.
	if s := reviewToolStats(&block{tool: "Write"}); s != "" {
		t.Fatalf("empty write stats = %q", s)
	}
}

// Given multi-line and single-line strings, When firstLine and restLines
// split them, Then firstLine returns the head, restLines the tail, and a
// single line yields no rest.
func TestRestLinesAndFirstLine(t *testing.T) {
	if got := firstLine("one\ntwo\nthree"); got != "one" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := restLines("one\ntwo\nthree\n"); len(got) != 2 || got[0] != "two" || got[1] != "three" {
		t.Fatalf("restLines = %v", got)
	}
	if got := restLines("single"); got != nil {
		t.Fatalf("restLines(single) = %v, want nil", got)
	}
}

// Given one block of each kind, When reviewLinesWithStarts renders folded
// and expanded passes plus edge cases (blank result, empty review, empty
// prompt), Then each pass shows its fold summaries, diffs, selection
// marker, and placeholders.
func TestReviewLinesRendersEveryBlock(t *testing.T) {
	m := New(nil, nil, configStub())
	m.blocks = []block{
		{kind: blockUser, text: "prompt line\nwrapped tail"},
		{kind: blockAssistant, text: "answer"},
		{kind: blockReasoning, text: "thought one\nthought two"},
		{kind: blockTool, tool: "Edit", args: map[string]any{
			"file_path": "/tmp/x", "old_string": "a", "new_string": "b",
		}, result: "edited", hasRes: true},
		{kind: blockSystem, text: "system line"},
	}
	m.reviewFolded = map[int]bool{}
	// Default pass: everything folded (tool and reasoning) — plus the
	// empty-user variant.
	lines, starts := m.reviewLinesWithStarts()
	joined := strings.Join(lines, "\n")
	if len(starts) != len(m.blocks) {
		t.Fatalf("starts = %v, want one per block", starts)
	}
	if !strings.Contains(joined, "prompt line") || !strings.Contains(joined, "wrapped tail") {
		t.Fatalf("user block missing rest lines:\n%s", joined)
	}
	if !strings.Contains(joined, "thought (2 lines)") {
		t.Fatalf("folded reasoning missing:\n%s", joined)
	}
	if !strings.Contains(joined, "[enter] expand") || !strings.Contains(joined, "⎿ edited") {
		t.Fatalf("folded tool summary missing:\n%s", joined)
	}
	if !strings.Contains(joined, "system line") {
		t.Fatalf("system block missing:\n%s", joined)
	}
	if !strings.Contains(joined, "+1") { // reviewToolStats on the edit
		t.Fatalf("edit stats missing:\n%s", joined)
	}
	// Expanded pass: unfolded tool args, diff lines, and the result body.
	for i := range m.blocks {
		m.reviewFolded[i] = false
	}
	m.reviewSel = 3 // the tool block carries the ❯ marker
	lines, _ = m.reviewLinesWithStarts()
	joined = strings.Join(lines, "\n")
	for _, want := range []string{"❯ ⏺ Edit", "file_path:", "- a", "+ b", "⎿", "edited", "[enter] fold"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expanded review missing %q:\n%s", want, joined)
		}
	}
	// A tool result with no output hides the summary leaf.
	m.blocks = []block{{kind: blockTool, tool: "Bash", args: map[string]any{"command": "ls"}, result: "  \n"}}
	m.reviewFolded = map[int]bool{}
	lines, _ = m.reviewLinesWithStarts()
	if strings.Contains(strings.Join(lines, "\n"), "⎿ (no output)") {
		t.Fatalf("blank result must hide the summary leaf:\n%s", strings.Join(lines, "\n"))
	}
	// Empty review renders the placeholder.
	m.blocks = nil
	lines, _ = m.reviewLinesWithStarts()
	if !strings.Contains(strings.Join(lines, "\n"), "(nothing to review yet)") {
		t.Fatalf("empty review placeholder missing:\n%s", strings.Join(lines, "\n"))
	}
	// An empty user prompt renders the (empty) marker.
	m.blocks = []block{{kind: blockUser, text: ""}}
	lines, _ = m.reviewLinesWithStarts()
	if !strings.Contains(strings.Join(lines, "\n"), "(empty)") {
		t.Fatalf("empty user marker missing:\n%s", strings.Join(lines, "\n"))
	}
}

// Given successive stream chunks of the same kind and then a different
// kind, When appendStreamText appends, Then same-kind chunks join one
// block and the different kind starts a new block.
func TestAppendStreamTextJoinsAndStarts(t *testing.T) {
	m := New(nil, nil, configStub())
	m.appendStreamText(blockAssistant, "one")
	m.appendStreamText(blockAssistant, " two")
	if got := m.blocks[0].text; got != "one two" {
		t.Fatalf("stream text = %q", got)
	}
	// A different kind starts a new block.
	m.appendStreamText(blockReasoning, "think")
	if len(m.blocks) != 2 || m.blocks[1].kind != blockReasoning || m.blocks[1].text != "think" {
		t.Fatalf("blocks = %+v", m.blocks)
	}
}

// configStub returns a bare config for model construction in tests that do
// not care about it.
func configStub() config.Config { return config.Config{} }
