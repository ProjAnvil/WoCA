package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"

	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"
)

// Given write calls spanning partial lines, When flush runs, Then the
// fragments join into complete transcript lines.
func TestModelWriteAccumulatesLines(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.write("hello ")
	m.write("wor")
	m.write("ld\nnext")
	m.flush()
	if len(m.lines) != 2 || m.lines[0] != "hello world" || m.lines[1] != "next" {
		t.Fatalf("lines = %+v", m.lines)
	}
}

// Given custom stream deltas and an updates chunk carrying a tool call,
// When the renderer emits them, Then the deltas arrive as stream messages
// and the tool call as a toolCallMsg with its args.
func TestRendererEmitsDeltasAndTools(t *testing.T) {
	m := New(nil, nil, config.Config{})
	ch := make(chan tea.Msg, 8)
	r := m.renderer(ch)
	r(lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: "hello "})
	r(lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: "world"})
	r(lggraph.StreamChunk{Mode: lggraph.StreamUpdates, Payload: map[string]any{"model": map[string]any{"messages": []messages.Message{
		{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{{Name: "Bash", Args: map[string]any{"command": "ls"}}}},
	}}}})

	if s := string((<-ch).(streamMsg)); s != "hello " {
		t.Fatalf("delta 1 = %q", s)
	}
	if s := string((<-ch).(streamMsg)); s != "world" {
		t.Fatalf("delta 2 = %q", s)
	}
	tc := (<-ch).(toolCallMsg)
	if tc.name != "Bash" || tc.args["command"] != "ls" {
		t.Fatalf("tool call = %+v", tc)
	}
}

// Given a compaction note stream chunk, When the renderer emits it, Then
// it renders as one "context compacted" status line, not as an answer.
func TestRendererShowsCompactionNote(t *testing.T) {
	m := New(nil, nil, config.Config{})
	ch := make(chan tea.Msg, 8)
	r := m.renderer(ch)
	r(lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: agent.CompactionNote{Before: 1200, After: 300}})
	msg, ok := (<-ch).(streamMsg)
	if !ok || !strings.Contains(string(msg), "context compacted") {
		t.Fatalf("compaction note rendered as %+v", msg)
	}
}

// Given a padded multi-line string and an empty one, When summarize
// trims, Then it keeps the first line trimmed and empty input renders the
// placeholder.
func TestSummarize(t *testing.T) {
	if summarize("  a\nb  ") != "a" {
		t.Fatalf("summarize = %q", summarize("  a\nb  "))
	}
	if summarize("") != "(no output)" {
		t.Fatalf("summarize empty = %q", summarize(""))
	}
}

// Given a model with transcript content, When the view renders, Then it
// contains the prompt character and the rounded box border.
func TestViewContainsPromptBox(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.write("hello")
	v := m.View()
	if !strings.Contains(v, "❯") {
		t.Fatalf("view missing ❯ prompt: %q", v)
	}
	if !strings.Contains(v, "╭") {
		t.Fatalf("view missing rounded box border: %q", v)
	}
}

// Given known and unknown tool names, When toolColor maps them, Then it
// returns without panicking.
func TestToolColorNoPanic(t *testing.T) {
	for _, name := range []string{"Bash", "Read", "Edit", "TodoWrite", "Unknown"} {
		_ = toolColor(name) // must not panic
	}
}

// Given an empty conversation, When the view renders, Then the welcome
// banner shows.
func TestViewShowsBannerWhenEmpty(t *testing.T) {
	m := New(nil, nil, config.Config{})
	v := m.View()
	if !strings.Contains(v, "Welcome to woca") {
		t.Fatalf("banner missing: %q", v)
	}
}

// Given an edit pair of old and new strings, When diffLines renders, Then
// it yields one line per side carrying its content.
func TestDiffLines(t *testing.T) {
	lines := diffLines(map[string]any{"old_string": "foo", "new_string": "bar"})
	if len(lines) != 2 {
		t.Fatalf("diff lines = %v", lines)
	}
	if !strings.Contains(lines[0], "foo") || !strings.Contains(lines[1], "bar") {
		t.Fatalf("diff lines = %v", lines)
	}
}

// Given a running model with in-flight tools and an idle one, When the
// view renders, Then the running view shows the spinner tree with the
// tools and the idle view shows no spinner.
func TestViewShowsSpinnerTree(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.running = true
	m.inFlight = []string{"Bash", "Read"}
	v := m.View()
	if !strings.Contains(v, "Bash") || !strings.Contains(v, "Read") {
		t.Fatalf("spinner tree missing: %q", v)
	}
	idle := New(nil, nil, config.Config{})
	if strings.Contains(idle.View(), "thinking") {
		t.Fatalf("idle view should not show a spinner: %q", idle.View())
	}
}

// Given an updates chunk carrying a tool call, When the renderer emits
// it, Then the tool chip is followed by an inFlightMsg naming the tool.
func TestRendererEmitsInFlight(t *testing.T) {
	m := New(nil, nil, config.Config{})
	ch := make(chan tea.Msg, 8)
	r := m.renderer(ch)
	r(lggraph.StreamChunk{Mode: lggraph.StreamUpdates, Payload: map[string]any{"model": map[string]any{"messages": []messages.Message{
		{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{{ID: "1", Name: "Bash", Args: map[string]any{"command": "ls"}}}},
	}}}})
	<-ch // tool chip
	msg := <-ch
	flight, ok := msg.(inFlightMsg)
	if !ok || len(flight) != 1 || flight[0] != "Bash" {
		t.Fatalf("inFlight = %#v", msg)
	}
}

// Given slash prefixes and a plain input, When suggestions filter, Then
// the bare slash lists the whole catalog, prefixes narrow in order, and
// plain input yields none.
func TestSuggestions(t *testing.T) {
	if got := suggestions("/"); len(got) != len(slashCommands) {
		t.Fatalf("suggestions(/) = %v, want all %d", got, len(slashCommands))
	}
	if got := suggestions("/h"); len(got) != 2 || got[0].name != "/help" || !containsCmd(got, "/hooks") {
		t.Fatalf("suggestions(/h) = %v", got)
	}
	if got := suggestions("hi"); got != nil {
		t.Fatalf("suggestions(hi) = %v, want nil", got)
	}
	pms := suggestions("/p")
	if len(pms) < 1 || pms[0].name != "/permissions" || !containsCmd(pms, "/plugins") {
		t.Fatalf("suggestions(/p) = %v", pms)
	}
}

// Given arrow keys and typed runes, When Update handles them, Then the
// arrows append nothing and the runes type into the input.
func TestArrowKeysDoNotAppendText(t *testing.T) {
	m := New(nil, nil, config.Config{})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.input != "" {
		t.Fatalf("arrow keys must not append text, got %q", m.input)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a', 'b'}})
	if m.input != "ab" {
		t.Fatalf("typed runes should append, got %q", m.input)
	}
}

// Given an input line with the cursor between characters, When
// renderInput renders, Then both sides of the cursor appear.
func TestRenderInputCursor(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.input = "ab"
	m.cursor = 1
	got := m.renderInput()
	if !strings.Contains(got, "a") || !strings.Contains(got, "b") {
		t.Fatalf("renderInput = %q", got)
	}
}

// Given an input with the cursor at the end, When left and backspace run,
// Then the cursor steps left and backspace removes the character before
// it.
func TestCursorMovementAndBackspace(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.input = "abc"
	m.cursor = 3
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if m.cursor != 2 {
		t.Fatalf("left cursor = %d, want 2", m.cursor)
	}
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.input != "ac" || m.cursor != 1 {
		t.Fatalf("backspace input=%q cursor=%d", m.input, m.cursor)
	}
}

// Given an open "/" menu, When down, tab, and a further down run, Then
// the highlight moves without touching the input, tab completes the
// highlighted command, and the narrowed list clamps the selection without
// panicking.
func TestCommandPaletteNavigationClamps(t *testing.T) {
	m := New(nil, nil, config.Config{})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if m.sel != 0 {
		t.Fatalf("initial sel = %d", m.sel)
	}
	// Down only moves the highlight; it does not change the input.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	cmds := suggestions("/")
	if len(cmds) < 2 {
		t.Fatalf("expected a command catalog, got %d", len(cmds))
	}
	if m.sel != 1 || m.input != "/" {
		t.Fatalf("after down: sel=%d input=%q", m.sel, m.input)
	}
	// Tab completes the highlighted command.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.input != cmds[1].name {
		t.Fatalf("tab input = %q, want %s", m.input, cmds[1].name)
	}
	// Down again must not panic: the list narrowed to one entry, so sel clamps.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.input != cmds[1].name {
		t.Fatalf("down input = %q", m.input)
	}
}

func containsCmd(list []command, name string) bool {
	for _, c := range list {
		if c.name == name {
			return true
		}
	}
	return false
}
