// sidebar.go renders and drives the TUI's workspace/session sidebar: row
// building with collapsible workspace groups, cursor and key handling, and
// activation.

package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/projanvil/woca/internal/session"
)

// The session sidebar: a persistent left pane listing workspaces with their
// sessions plus a new-chat entry. ctrl+b moves the keyboard between the
// sidebar and the composer (rebindable via the focus:sidebar action; ctrl+r
// is a legacy alias); picking a session switches the live conversation
// (sessions.go owns what that means).

// Sidebar layout: below this terminal width the sidebar hides and the main
// pane takes the full row (the transcript stays usable on narrow terminals).
const (
	sideMinWindow = 60
	sideWidth     = 26
)

// sideRowKind classifies one sidebar row.
type sideRowKind int

const (
	sideNewChat sideRowKind = iota
	sideWorkspace
	sideSession
)

// sideRow is one rendered sidebar row.
type sideRow struct {
	kind   sideRowKind
	ws     string // workspace path (workspace and session rows)
	wsName string // workspace display name
	id     string // session id (session rows)
	title  string
	active bool // the active session's row
}

// toggleSidebar moves the keyboard between the sidebar and the composer,
// refreshing the listing when the sidebar takes focus (another surface — a
// running serve, another TUI — may have changed the store) and parking the
// cursor on the active session.
func (m *Model) toggleSidebar() {
	m.sideFocus = !m.sideFocus
	if m.sideFocus {
		m.refreshSidebar()
		m.selectActiveRow()
	}
}

// refreshSidebar reloads the session index and rebuilds the rows, pinning
// the cursor to its row's identity (the same session, else the same
// workspace header) so refreshes never yank it away.
func (m *Model) refreshSidebar() {
	var pinSession, pinWS string
	if r := m.sideRowAt(m.sideSel); r != nil {
		pinSession, pinWS = r.id, r.ws
	}
	m.sideRows = m.buildSideRows()
	for i, r := range m.sideRows {
		if pinSession != "" && r.kind == sideSession && r.id == pinSession {
			m.sideSel = i
			return
		}
	}
	for i, r := range m.sideRows {
		if pinWS != "" && r.kind == sideWorkspace && r.ws == pinWS {
			m.sideSel = i
			return
		}
	}
	if !m.selectActiveRow() {
		m.sideSel = 0
	}
}

// selectActiveRow parks the cursor on the active session's row (false when
// the store lists none).
func (m *Model) selectActiveRow() bool {
	for i, r := range m.sideRows {
		if r.kind == sideSession && r.active {
			m.sideSel = i
			return true
		}
	}
	return false
}

// buildSideRows assembles the sidebar rows: the new-chat entry, then one
// group per workspace (ordered by its newest session), sessions newest
// first. The active session appears even before its first save, as a virtual
// row in its workspace group at the top.
func (m *Model) buildSideRows() []sideRow {
	rows := []sideRow{{kind: sideNewChat}}
	if !m.sess.enabled() {
		return rows
	}
	index := session.ReadIndex(m.sess.dir)
	// Sessions newest first (UpdatedAt is RFC3339, so lexicographic order
	// is chronological — the same ordering the web listing applies); groups
	// then emerge in their newest member's order.
	metas := make([]session.Meta, 0, len(index))
	for _, meta := range index {
		metas = append(metas, meta)
	}
	slices.SortFunc(metas, func(a, b session.Meta) int { return strings.Compare(b.UpdatedAt, a.UpdatedAt) })

	type group struct {
		ws, name string
		rows     []sideRow
	}
	groups := map[string]*group{}
	var order []*group
	into := func(ws, name string) *group {
		if g, ok := groups[ws]; ok {
			return g
		}
		if name == "" {
			name = session.DisplayName(ws)
		}
		g := &group{ws: ws, name: name}
		groups[ws] = g
		order = append(order, g)
		return g
	}
	for _, meta := range metas {
		g := into(meta.Workspace, meta.WorkspaceName)
		row := sideRow{kind: sideSession, ws: meta.Workspace, wsName: g.name, id: meta.ID, title: meta.Title}
		if row.title == "" {
			row.title = "New session"
		}
		if meta.ID == m.sess.id {
			row.active = true
		}
		g.rows = append(g.rows, row)
	}
	// The active session before its first save: a virtual row in a group at
	// the TOP (the workspace the user works in now), so the current chat is
	// always listed even mid-conversation.
	if m.sess.id != "" {
		if _, saved := index[m.sess.id]; !saved {
			g := into(m.sess.workspace, "")
			g.rows = append(g.rows, sideRow{
				kind: sideSession, ws: g.ws, wsName: g.name, id: m.sess.id,
				title: session.Title(m.history), active: true,
			})
			if i := slices.Index(order, g); i > 0 {
				order = slices.Concat([]*group{g}, slices.Delete(order, i, i+1))
			}
		}
	}
	for _, g := range order {
		rows = append(rows, sideRow{kind: sideWorkspace, ws: g.ws, wsName: g.name})
		if m.sideCollapsed[g.ws] {
			rows[len(rows)-1].title = fmt.Sprintf("(%d)", len(g.rows))
			continue
		}
		rows = append(rows, g.rows...)
	}
	return rows
}

// sidebarKey handles one keypress while the sidebar owns the keyboard.
// Overlays and exit chords fall through to the base handler (return false);
// printable typing releases focus back to the composer and re-delivers the
// key there.
func (m *Model) sidebarKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		if m.sideSel > 0 {
			m.sideSel--
		}
		return true, nil
	case "down", "j":
		if m.sideSel < len(m.sideRows)-1 {
			m.sideSel++
		}
		return true, nil
	case "left", "h":
		if r := m.sideRowAt(m.sideSel); r != nil && r.kind == sideWorkspace {
			m.collapseWorkspace(r.ws, true)
		}
		return true, nil
	case "right", "l":
		if r := m.sideRowAt(m.sideSel); r != nil && r.kind == sideWorkspace {
			m.collapseWorkspace(r.ws, false)
		}
		return true, nil
	case " ":
		// Space toggles the workspace header under the cursor; sessions and
		// the new-chat entry take enter.
		if r := m.sideRowAt(m.sideSel); r != nil && r.kind == sideWorkspace {
			m.collapseWorkspace(r.ws, !m.sideCollapsed[r.ws])
		}
		return true, nil
	case "enter":
		return true, m.sidebarActivate()
	case "n":
		return true, m.startNewChat(m.cursorWorkspace())
	case "esc", "tab":
		m.sideFocus = false
		return true, nil
	}
	if len(msg.Runes) > 0 && msg.Type == tea.KeyRunes {
		// Typing releases the sidebar: the key re-delivers to the composer.
		m.sideFocus = false
		return false, nil
	}
	return false, nil
}

// sideRowAt returns the row under the cursor (nil when out of range).
func (m *Model) sideRowAt(i int) *sideRow {
	if i >= 0 && i < len(m.sideRows) {
		return &m.sideRows[i]
	}
	return nil
}

// cursorWorkspace resolves the workspace the sidebar cursor points at: a
// workspace row's own group, a session row's group, or the active workspace
// (new-chat row and fallback).
func (m *Model) cursorWorkspace() string {
	if r := m.sideRowAt(m.sideSel); r != nil && r.ws != "" {
		return r.ws
	}
	return m.activeWorkspace()
}

// collapseWorkspace sets a workspace's collapsed flag and rebuilds the rows
// (the header keeps its pinned cursor).
func (m *Model) collapseWorkspace(ws string, collapsed bool) {
	if collapsed {
		m.sideCollapsed[ws] = true
	} else {
		delete(m.sideCollapsed, ws)
	}
	m.refreshSidebar()
}

// sidebarActivate opens the row under the cursor: sessions switch the live
// conversation, workspace headers expand/collapse, the new-chat row starts a
// chat in the active workspace.
func (m *Model) sidebarActivate() tea.Cmd {
	r := m.sideRowAt(m.sideSel)
	if r == nil {
		return nil
	}
	switch r.kind {
	case sideNewChat:
		return m.startNewChat(m.activeWorkspace())
	case sideWorkspace:
		m.collapseWorkspace(r.ws, !m.sideCollapsed[r.ws])
		return nil
	case sideSession:
		// Opening a session (or re-selecting the active one) hands the
		// keyboard back to the composer — the sidebar is a means, not a
		// mode.
		m.sideFocus = false
		if r.active {
			return nil
		}
		return m.switchSession(r.id)
	}
	return nil
}

// sidebarView renders the left pane: a header, the new-chat entry, and the
// workspace groups with their sessions (collapsed groups show a count). The
// cursor row highlights while the sidebar owns the keyboard; the active
// session carries a marker otherwise. Rows scroll to keep the cursor visible.
func (m *Model) sidebarView() string {
	// The visible-row budget: header + blank + rows, bounded by the
	// viewport height (terminal height minus the composer/footer reserve).
	maxRows := max(m.height-3, 1)
	start := 0
	if m.sideSel >= maxRows {
		start = m.sideSel - maxRows + 1
	}
	if start > len(m.sideRows)-maxRows {
		start = max(len(m.sideRows)-maxRows, 0)
	}
	end := min(start+maxRows, len(m.sideRows))

	var b strings.Builder
	b.WriteString(boldDimStyle.Render("woca") + dimStyle.Render(" · "+m.version))
	b.WriteString("\n\n")
	for i := start; i < end; i++ {
		r := m.sideRows[i]
		b.WriteString(m.renderSideRow(r, m.sideFocus && i == m.sideSel))
		b.WriteString("\n")
	}
	// Focus legend at the bottom keeps the pane's key grammar discoverable.
	legend := "↑↓ · enter open"
	if m.sideFocus {
		legend = "↑↓ move · n new · esc back"
	}
	b.WriteString("\n")
	b.WriteString(dimStyle.Render(truncateRunesTo(legend, sideWidth-2)))
	return b.String()
}

// renderSideRow renders one sidebar row, padded to the pane width. Selected
// rows take the selection style; the active session and workspace headers
// stand out among the dim rows.
func (m *Model) renderSideRow(r sideRow, selected bool) string {
	var text string
	switch r.kind {
	case sideNewChat:
		text = "+ new chat"
	case sideWorkspace:
		caret := "▾"
		if m.sideCollapsed[r.ws] {
			caret = "▸"
		}
		text = caret + " " + r.wsName
		if r.title != "" {
			text += " " + r.title
		}
	case sideSession:
		marker := " "
		if r.active {
			marker = "●"
		}
		text = marker + " " + r.title
	}
	text = truncateRunesTo(text, sideWidth-2)
	pad := strings.Repeat(" ", max(sideWidth-2-lipgloss.Width(text), 0))
	switch {
	case selected:
		return selStyle.Render(" " + text + pad)
	case r.active:
		return promptStyle.Render(" "+text) + pad
	case r.kind == sideWorkspace:
		return boldDimStyle.Render(" "+text) + pad
	default:
		return dimStyle.Render(" "+text) + pad
	}
}

// truncateRunesTo truncates s to at most n runes (appending an ellipsis when
// it cut anything).
func truncateRunesTo(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	return string(r[:n-1]) + "…"
}
