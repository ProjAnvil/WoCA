package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"
	lggraph "github.com/projanvil/langchain-golang/langgraph/graph"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/internal/session"
)

// driveRun submits a prompt and pumps the run channel to completion.
func driveRun(t *testing.T, m *Model, text string) *Model {
	t.Helper()
	m.input = text
	mm, _ := m.Update(key("enter"))
	m = mm.(*Model)
	return drainUntilDone(t, m, m.ch)
}

// Given a full run whose model makes a tool call, When the structured
// transcript is built, Then it records the prompt, a tool block carrying
// the full args and result, and the answer.
func TestRunRecordsStructuredBlocks(t *testing.T) {
	m := newConsoleModel(t,
		messages.Message{Role: messages.RoleAI, ToolCalls: []messages.ToolCall{
			{ID: "r1", Name: "Bash", Args: map[string]any{"command": "echo hi"}},
		}},
		messages.AI("done"),
	)
	m = driveRun(t, m, "run it")

	var user, tool, answer bool
	for i := range m.blocks {
		b := &m.blocks[i]
		switch b.kind {
		case blockUser:
			if b.text == "run it" {
				user = true
			}
		case blockTool:
			if b.tool == "Bash" && b.args["command"] == "echo hi" && b.hasRes {
				tool = true
			}
		case blockAssistant:
			if strings.Contains(b.text, "done") {
				answer = true
			}
		}
	}
	if !user || !tool || !answer {
		t.Fatalf("blocks incomplete: user=%v tool=%v answer=%v — %+v", user, tool, answer, m.blocks)
	}
}

// Given two ReasoningDelta chunks through the renderer, When the live
// view flushes, Then the chunks join into one dim reasoning block and the
// transcript shows the streamed text.
func TestReasoningStreamsDimmedAndRecordsBlock(t *testing.T) {
	m := New(nil, nil, config.Config{})
	ch := make(chan tea.Msg, 4)
	r := m.renderer(ch)
	r(reasoningChunk("step one "))
	r(reasoningChunk("step two"))

	mm, _ := m.Update(<-ch)
	m = mm.(*Model)
	mm, _ = m.Update(<-ch)
	m = mm.(*Model)
	m.flush()

	if len(m.blocks) != 1 || m.blocks[0].kind != blockReasoning || m.blocks[0].text != "step one step two" {
		t.Fatalf("reasoning block = %+v", m.blocks)
	}
	if !strings.Contains(strings.Join(m.lines, "\n"), "step one step two") {
		t.Fatalf("live transcript missing the reasoning text:\n%s", strings.Join(m.lines, "\n"))
	}
}

// Given two completed turns, When ctrl+o opens the review overlay, { and }
// jump between prompts, and esc closes, Then the overlay renders
// full-screen over the composer, prompt jumps land on the user blocks,
// and esc returns to the base view.
func TestReviewOverlayLifecycle(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m = driveRun(t, m, "first prompt")
	m = driveRun(t, m, "second prompt")

	m = press(m, ctrlKey("ctrl+o"))
	if m.overlay != overlayReview {
		t.Fatal("ctrl+o must open the review overlay")
	}
	view := m.View()
	if !strings.Contains(view, "transcript review") || !strings.Contains(view, "first prompt") {
		t.Fatalf("review view missing blocks:\n%s", view)
	}
	// The overlay replaces the base composer.
	if strings.Contains(view, "! bash · / commands") {
		t.Fatalf("review overlay must be full-screen:\n%s", view)
	}

	// Walking with { jumps to the previous user block.
	m = press(m, key("{"))
	if m.blocks[m.reviewSel].kind != blockUser || m.blocks[m.reviewSel].text != "first prompt" {
		t.Fatalf("{{} did not jump to the previous prompt: sel=%d", m.reviewSel)
	}
	m = press(m, key("}"))
	if m.blocks[m.reviewSel].kind != blockUser || m.blocks[m.reviewSel].text != "second prompt" {
		t.Fatalf("{}} did not jump to the next prompt: sel=%d", m.reviewSel)
	}

	// esc closes back to the base view.
	m = press(m, key("esc"))
	if m.overlay != overlayNone {
		t.Fatal("esc must close the review overlay")
	}
	if !strings.Contains(m.View(), "! bash · / commands") {
		t.Fatal("base view missing after closing the overlay")
	}
}

// Given a tool block with a 500-char result in the review overlay, When
// enter unfolds it, Then the collapsed view truncates the result and the
// expanded view shows it untruncated.
func TestReviewToolBlockUnfolds(t *testing.T) {
	long := strings.Repeat("x", 500)
	m := New(nil, nil, config.Config{})
	mm, _ := m.Update(toolCallMsg{id: "b1", name: "Bash", args: map[string]any{"command": "cat big"}})
	m = mm.(*Model)
	mm, _ = m.Update(toolResultMsg{id: "b1", content: long})
	m = mm.(*Model)

	m.openReview()
	// Find the tool block.
	sel := -1
	for i := range m.blocks {
		if m.blocks[i].kind == blockTool {
			sel = i
			break
		}
	}
	if sel < 0 {
		t.Fatal("no tool block recorded")
	}
	m.reviewSel = sel
	collapsed := m.View()
	if strings.Contains(collapsed, strings.Repeat("x", 300)) {
		t.Fatalf("collapsed view must truncate the result:\n%s", collapsed)
	}
	m = press(m, key("enter")) // unfold
	expanded := m.View()
	if !strings.Contains(expanded, long) {
		t.Fatalf("expanded view must show the full result:\n%s", expanded)
	}
}

// Given an open review overlay, When stream messages arrive, Then the
// base transcript keeps appending (the overlay does not stall updates).
func TestOverlayKeysWhileRunningKeepsBaseUpdating(t *testing.T) {
	m := New(nil, nil, config.Config{})
	m.openReview()
	mm, _ := m.Update(streamMsg("still streaming"))
	m = mm.(*Model)
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "still streaming") {
		t.Fatal("an open overlay must not block base updates")
	}
}

// Given an open palette, When a fuzzy filter is typed and enter executes
// the highlight, Then slash filters match only commands, the palette
// closes, and the command runs through the console layer.
func TestPaletteFiltersAndRuns(t *testing.T) {
	m := newConsoleModel(t, messages.AI("ok"))
	m = press(m, ctrlKey("ctrl+k"))
	if m.overlay != overlayPalette {
		t.Fatal("ctrl+k must open the palette")
	}
	for _, r := range "/th" {
		m = press(m, key(string(r)))
	}
	filtered := m.paletteFiltered()
	if len(filtered) == 0 || filtered[0].name != "/theme" {
		t.Fatalf("filter '/th' = %+v", filtered)
	}
	for _, c := range filtered {
		if c.group != groupCommands {
			t.Fatalf("slash filter must only match commands: %+v", filtered)
		}
	}
	m = press(m, key("enter"))
	if m.overlay != overlayNone {
		t.Fatal("enter must close the palette")
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "theme") {
		t.Fatalf("palette command did not run:\n%s", strings.Join(m.lines, "\n"))
	}
}

// Given two persisted sessions in two workspaces, When ctrl+r focuses the
// sidebar and enter picks a session, Then the rows list new-chat, group
// headers, and sessions (with an active row), the two-pane layout renders,
// ctrl+r toggles focus off, and the pick restores the transcript and moves
// the active session.
func TestSidebarListsAndSwitches(t *testing.T) {
	dir := t.TempDir()
	a := newFakeAgent(t, messages.AI("ok"))
	cfg := config.Config{WorkDir: "/tmp/woca-side"}
	m := New(a, nil, cfg)
	WithSessionDir(dir)(m)

	// Two persisted sessions in two workspaces, one being the active one.
	writeSession := func(id, ws, prompt string) {
		msgs := []messages.Message{messages.Human(prompt), messages.AI("answer")}
		if err := session.Save(filepath.Join(dir, id+".jsonl"), msgs); err != nil {
			t.Fatal(err)
		}
		if err := session.UpsertIndexEntry(dir, session.Meta{
			ID: id, Workspace: ws, WorkspaceName: session.DisplayName(ws),
			UpdatedAt: time.Now().Format(time.RFC3339), Title: prompt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeSession("sess-a", cfg.WorkDir, "alpha prompt")
	writeSession("sess-b", "/tmp/woca-other", "beta prompt")

	m = press(m, ctrlKey("ctrl+r"))
	if !m.sideFocus {
		t.Fatal("ctrl+r must focus the sidebar")
	}
	if len(m.sideRows) != 6 { // new-chat + 2 workspace headers + 3 sessions (incl. the active virtual row)
		t.Fatalf("sidebar rows = %+v", m.sideRows)
	}
	// The two-pane layout renders once the terminal size is known: sidebar
	// on the left (new-chat entry, workspace groups), main pane on the right.
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mm.(*Model)
	view := m.View()
	if !strings.Contains(view, "new chat") || !strings.Contains(view, "woca-side") || !strings.Contains(view, "alpha prompt") {
		t.Fatalf("sidebar pane missing entries:\n%s", view)
	}
	if !strings.Contains(view, "❯") {
		t.Fatalf("main pane missing the composer:\n%s", view)
	}
	// The active (virtual) session row must exist in the startup workspace.
	found := false
	for _, r := range m.sideRows {
		if r.kind == sideSession && r.active {
			found = true
		}
	}
	if !found {
		t.Fatalf("sidebar missing the active session row: %+v", m.sideRows)
	}
	// ctrl+r again releases the sidebar (toggle), then re-focus and select.
	m = press(m, ctrlKey("ctrl+r"))
	if m.sideFocus {
		t.Fatal("ctrl+r must release the sidebar")
	}
	m = press(m, ctrlKey("ctrl+r"))
	m.sideSel = 2 // sess-a row (new-chat, header, session)
	m = press(m, key("enter"))
	if m.sideFocus {
		t.Fatal("enter on a session must keep focus on the composer")
	}
	if len(m.history) != 2 || m.history[0].Content != "alpha prompt" {
		t.Fatalf("switch did not load sess-a: %+v", m.history)
	}
	if m.sess.id != "sess-a" {
		t.Fatalf("active session = %q, want sess-a", m.sess.id)
	}
	m.flush()
	if !strings.Contains(strings.Join(m.lines, "\n"), "resumed session") {
		t.Fatalf("transcript missing the resume notice:\n%s", strings.Join(m.lines, "\n"))
	}
}

// reasoningChunk builds a custom-stream chunk carrying a reasoning delta.
func reasoningChunk(text string) lggraph.StreamChunk {
	return lggraph.StreamChunk{Mode: lggraph.StreamCustom, Payload: agent.ReasoningDelta{Text: text}}
}
