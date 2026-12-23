package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/internal/session"
)

// withSideRows seeds a sidebar with one flat workspace group plus the active
// virtual row, returning the indices of the new-chat, workspace, session,
// and active rows.
func withSideRows(t *testing.T, m *Model, n int) (newChat, ws, first, last, active int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{
			ID:        session.NewID(),
			Workspace: "/tmp/woca-side",
			UpdatedAt: time.Now().Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			Title:     "session " + string(rune('a'+i-1)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	m.refreshSidebar()
	for i, r := range m.sideRows {
		switch {
		case r.kind == sideNewChat:
			newChat = i
		case r.kind == sideWorkspace:
			ws = i
		case r.active:
			active = i
		case first == 0 && r.kind == sideSession:
			first = i
		}
		if r.kind == sideSession {
			last = i
		}
	}
	return newChat, ws, first, last, active
}

// Given a focused sidebar with rows, When down/j, up/k, left/h, right/l,
// space, esc, tab, and ctrl+k run, Then walking clamps at both ends,
// collapse and expand pin the header under the cursor, session and
// new-chat rows ignore collapse keys, esc and tab release focus, and
// ctrl+k falls through to the palette.
func TestSidebarKeyNavigation(t *testing.T) {
	m := newSidebarModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	newChat, ws, first, last, active := withSideRows(t, m, 3)
	m.sideSel = active
	m.sideFocus = true

	// down/j walk to the last row and clamp; up/k walk back and clamp.
	m = press(m, key("down"))
	if m.sideSel != active+1 {
		t.Fatalf("down moved to %d", m.sideSel)
	}
	m = press(m, key("j"))
	if m.sideSel != active+2 {
		t.Fatalf("j moved to %d", m.sideSel)
	}
	for range 10 {
		m = press(m, key("down"))
	}
	if m.sideSel != last {
		t.Fatalf("down must clamp at the last row %d, got %d", last, m.sideSel)
	}
	for range 10 {
		m = press(m, key("k"))
	}
	if m.sideSel != 0 {
		t.Fatalf("up must clamp at row 0, got %d", m.sideSel)
	}

	// left/h collapse the workspace header; right/l expand it.
	m.sideSel = ws
	m = press(m, key("left"))
	if !m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("left must collapse the workspace")
	}
	if r := m.sideRowAt(m.sideSel); r == nil || r.kind != sideWorkspace || r.title == "" {
		t.Fatalf("collapsed header must stay pinned under the cursor: %+v", m.sideRows)
	}
	m = press(m, key("h"))
	if !m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("h must keep the workspace collapsed")
	}
	m = press(m, key("right"))
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("right must expand the workspace")
	}
	m = press(m, key("l")) // already expanded: no-op
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("l must not collapse")
	}

	// space toggles both ways.
	m = press(m, key(" "))
	if !m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("space must collapse")
	}
	m = press(m, key(" "))
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("space must expand")
	}

	// left/right on a session row do nothing.
	m.sideSel = first
	m = press(m, key("left"))
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("left on a session row must not collapse")
	}
	m.sideSel = newChat
	m = press(m, key(" "))
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("space on the new-chat row must not collapse")
	}

	// esc and tab hand the keyboard back.
	m.sideSel = first
	m = press(m, key("esc"))
	if m.sideFocus {
		t.Fatal("esc must release the sidebar")
	}
	m.sideFocus = true
	m = press(m, ctrlKey("tab"))
	if m.sideFocus {
		t.Fatal("tab must release the sidebar")
	}

	// Unhandled control chords fall through to the base handler (the model
	// stays intact; ctrl+k opens the palette there).
	m.sideFocus = true
	mm, _ := m.Update(ctrlKey("ctrl+k"))
	m = mm.(*Model)
	if m.overlay != overlayPalette {
		t.Fatal("ctrl+k must open the palette while the sidebar holds focus")
	}
}

// Given sidebar rows of each kind, When sidebarActivate runs on an
// out-of-range cursor, the active row, a workspace header, and a session
// row, Then the outcomes are no-op, focus release, collapse toggle, and a
// conversation switch respectively.
func TestSidebarActivateRows(t *testing.T) {
	m := newSidebarModel(t)
	_, ws, first, _, active := withSideRows(t, m, 2)

	// Out-of-range cursor: nothing happens.
	m.sideSel = len(m.sideRows) + 5
	if cmd := m.sidebarActivate(); cmd != nil {
		t.Fatalf("out-of-range activate must be a no-op, got %v", cmd)
	}

	// The active session row only hands the keyboard back.
	m.sideSel = active
	m.sideFocus = true
	if cmd := m.sidebarActivate(); cmd != nil {
		t.Fatalf("active row must not switch, got %v", cmd)
	}
	if m.sideFocus {
		t.Fatal("activating the active row must release focus")
	}

	// The workspace header row toggles collapse.
	m.sideSel = ws
	_ = m.sidebarActivate()
	if !m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("activating a workspace row must collapse it")
	}
	_ = m.sidebarActivate()
	if m.sideCollapsed["/tmp/woca-side"] {
		t.Fatal("activating a collapsed workspace row must expand it")
	}

	// A session row switches the live conversation (empty transcript file
	// counts as a fresh session: no resume marker, history empty).
	target := m.sideRows[first].id
	if err := session.Save(filepath.Join(m.sess.dir, target+".jsonl"), nil); err != nil {
		t.Fatal(err)
	}
	m.sideSel = first
	if cmd := m.sidebarActivate(); cmd != nil {
		t.Fatalf("switch returned a command: %v", cmd)
	}
	if m.sess.id != target {
		t.Fatalf("active id = %q, want %q", m.sess.id, target)
	}
	if len(m.history) != 0 {
		t.Fatalf("empty transcript must load no history, got %d", len(m.history))
	}
}

// Given a sidebar over a session with history, When the new-chat row
// activates, Then the conversation resets under a fresh id in the same
// workspace, focus releases, and the abandoned conversation persisted
// with its title.
func TestSidebarActivateNewChatRow(t *testing.T) {
	m := newSidebarModel(t)
	oldID := m.sess.id
	m.history = []messages.Message{messages.Human("hello")}
	m.refreshSidebar()
	m.sideSel = 0 // the new-chat row
	m.sideFocus = true
	if cmd := m.sidebarActivate(); cmd != nil {
		t.Fatalf("new chat returned a command: %v", cmd)
	}
	if len(m.history) != 0 || m.sideFocus {
		t.Fatalf("new chat must reset the conversation and release focus")
	}
	// The abandoned conversation persisted under its old id; the fresh chat
	// carries a new one in the same workspace.
	if meta, ok := session.ReadIndex(m.sess.dir)[oldID]; !ok || meta.Title != "hello" {
		t.Fatalf("abandoned conversation must persist: %+v", session.ReadIndex(m.sess.dir))
	}
	if m.sess.id == oldID {
		t.Fatal("new chat must mint a fresh session id")
	}
}

// Given the cursor on a workspace row, a session row, the new-chat row,
// and out of range, When cursorWorkspace resolves, Then the first two
// resolve their group and the last two fall back to the active workspace.
func TestCursorWorkspaceResolution(t *testing.T) {
	m := newSidebarModel(t)
	_, ws, first, _, _ := withSideRows(t, m, 1)

	// Cursor on the workspace row resolves its own group.
	m.sideSel = ws
	if got := m.cursorWorkspace(); got != "/tmp/woca-side" {
		t.Fatalf("cursorWorkspace(workspace row) = %q", got)
	}
	// Cursor on a session row resolves its group.
	m.sideSel = first
	if got := m.cursorWorkspace(); got != "/tmp/woca-side" {
		t.Fatalf("cursorWorkspace(session row) = %q", got)
	}
	// New-chat row and out-of-range cursors fall back to the active
	// workspace (the model's startup workdir here).
	m.sideSel = 0
	if got := m.cursorWorkspace(); got != m.cfg.WorkDir {
		t.Fatalf("cursorWorkspace(new chat) = %q, want %q", got, m.cfg.WorkDir)
	}
	m.sideSel = 99
	if got := m.cursorWorkspace(); got != m.cfg.WorkDir {
		t.Fatalf("cursorWorkspace(out of range) = %q", got)
	}
}

// Given the cursor on another workspace's header, When the n key opens a
// fresh chat, Then it opens in the workspace under the cursor, not the
// active one, and the focus releases.
func TestSidebarKeyNewChatUsesCursorWorkspace(t *testing.T) {
	m := newSidebarModel(t)
	if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{
		ID: session.NewID(), Workspace: "/tmp/other-ws",
		UpdatedAt: time.Now().Format(time.RFC3339), Title: "elsewhere",
	}); err != nil {
		t.Fatal(err)
	}
	m.refreshSidebar()
	for i, r := range m.sideRows {
		if r.kind == sideWorkspace && r.ws == "/tmp/other-ws" {
			m.sideSel = i
			break
		}
	}
	m.sideFocus = true
	mm, _ := m.Update(key("n"))
	m = mm.(*Model)
	if m.sess.workspace != "/tmp/other-ws" {
		t.Fatalf("new chat workspace = %q, want /tmp/other-ws", m.sess.workspace)
	}
	if m.sideFocus {
		t.Fatal("new chat must release the sidebar focus")
	}
}

// Given twenty-one sidebar rows in a short pane, When sidebarView renders
// with the active row selected, Then at most maxRows entries show and the
// active row's title stays visible.
func TestSidebarViewScrollsLongLists(t *testing.T) {
	m := newSidebarModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 8}) // maxRows = 5
	_, _, _, _, active := withSideRows(t, m, 20)       // 1 + 1 + 21 rows
	m.sideSel = active
	view := m.sidebarView()
	lines := strings.Split(strings.Split(view, "\n\n")[1], "\n")
	visible := 0
	for _, l := range lines {
		if strings.Contains(l, "session ") || strings.Contains(l, "New session") || strings.Contains(l, "woca-side") {
			visible++
		}
	}
	if visible > 5 {
		t.Fatalf("sidebar must cap visible rows at 5, got %d:\n%s", visible, view)
	}
	// The active row's title (New session) stays on screen.
	if !strings.Contains(view, "● New session") {
		t.Fatalf("scrolled sidebar must keep the active row visible:\n%s", view)
	}
}

// Given collapsed, expanded, selected, active, inactive, and over-long
// rows, When renderSideRow renders, Then collapsed headers show the caret
// and count, expanded ones the caret without an empty count, active
// sessions carry the marker, and long titles truncate with an ellipsis.
func TestRenderSideRowStyles(t *testing.T) {
	m := newSidebarModel(t)
	// Collapsed workspace header renders the ▸ caret and the count.
	m.sideCollapsed["/tmp/ws"] = true
	row := sideRow{kind: sideWorkspace, ws: "/tmp/ws", wsName: "ws", title: "(2)"}
	if s := m.renderSideRow(row, false); !strings.Contains(s, "▸") || !strings.Contains(s, "(2)") {
		t.Fatalf("collapsed header = %q", s)
	}
	// Expanded header renders ▾; an empty header title adds nothing.
	delete(m.sideCollapsed, "/tmp/ws")
	row.title = ""
	if s := m.renderSideRow(row, false); !strings.Contains(s, "▾") || strings.Contains(s, "()") {
		t.Fatalf("expanded header = %q", s)
	}
	// Session rows: the active row carries the marker, others a blank.
	if s := m.renderSideRow(sideRow{kind: sideSession, title: "t"}, true); !strings.Contains(s, "t") {
		t.Fatalf("selected session row = %q", s)
	}
	if s := m.renderSideRow(sideRow{kind: sideSession, title: "t", active: true}, false); !strings.Contains(s, "●") {
		t.Fatalf("active session row = %q", s)
	}
	if s := m.renderSideRow(sideRow{kind: sideSession, title: "t"}, false); strings.Contains(s, "●") {
		t.Fatalf("inactive session row = %q", s)
	}
	// Long titles truncate to the pane width with an ellipsis.
	long := strings.Repeat("x", 60)
	if s := m.renderSideRow(sideRow{kind: sideSession, title: long}, false); !strings.Contains(s, "…") {
		t.Fatalf("long title must truncate: %q", s)
	}
}

// Given short, long, zero-width, and multi-byte inputs, When
// truncateRunesTo cuts to a width, Then short strings pass through, long
// ones ellipsize, zero width empties, and multi-byte runes stay valid.
func TestTruncateRunesTo(t *testing.T) {
	if got := truncateRunesTo("abc", 5); got != "abc" {
		t.Fatalf("short string = %q", got)
	}
	if got := truncateRunesTo("abcdef", 4); got != "abc…" {
		t.Fatalf("truncated = %q", got)
	}
	if got := truncateRunesTo("abcdef", 0); got != "" {
		t.Fatalf("zero width = %q", got)
	}
	// Rune safety: a cut inside a multi-byte rune still yields valid text.
	if got := truncateRunesTo("你好世界", 3); got == "" || len([]rune(got)) != 3 {
		t.Fatalf("cjk truncation = %q", got)
	}
}

// Given an index entry with a blank title and workspace name, When the
// sidebar rows build, Then the title defaults to "New session" and the
// workspace name to the directory basename.
func TestBuildSideRowsDefaultsBlankTitles(t *testing.T) {
	m := newSidebarModel(t)
	if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{
		ID: "s-notitle", Workspace: "/tmp/nt", WorkspaceName: "",
		UpdatedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	m.refreshSidebar()
	found := false
	for _, r := range m.sideRows {
		if r.id == "s-notitle" {
			found = true
			if r.title != "New session" {
				t.Fatalf("blank title = %q, want New session", r.title)
			}
			if r.wsName != "nt" {
				t.Fatalf("blank workspace name = %q, want dir basename", r.wsName)
			}
		}
	}
	if !found {
		t.Fatalf("row missing: %+v", m.sideRows)
	}
}

// Given a 45-column terminal with sidebar rows, When the view renders,
// Then the sidebar is hidden and the composer still renders.
func TestViewNarrowFallbackDropsSidebar(t *testing.T) {
	m := newSidebarModel(t)
	_, _, _, _, _ = withSideRows(t, m, 1)
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 45, Height: 24})
	m = mm.(*Model)
	view := m.View()
	if strings.Contains(view, "new chat") {
		t.Fatalf("narrow terminal must hide the sidebar:\n%s", view)
	}
	if !strings.Contains(view, "❯") {
		t.Fatalf("narrow terminal must still render the composer:\n%s", view)
	}
}
