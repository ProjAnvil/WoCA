// views.go renders the TUI's bubbletea surface: the main layout, the
// input row and the width budgeting the transcript wraps into.
package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// View renders the two-pane layout: the session sidebar on the left
// (workspaces with their sessions, plus the new-chat entry) and the main
// pane (transcript, composer, status) on the right. An open overlay replaces
// the whole screen; the base view keeps updating underneath through Update.
func (m *Model) View() string {
	if m.overlay != overlayNone {
		return m.overlayView()
	}
	main := m.mainView(m.mainWidth())
	if m.width < sideMinWindow {
		return main
	}
	side := m.sidebarView()
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("8")).
		Render(strings.TrimSuffix(strings.Repeat("│\n", lipgloss.Height(side)), "\n"))
	return lipgloss.JoinHorizontal(lipgloss.Top, side, sep, main)
}

// mainWidth is the main pane's wrapping width (full width without the
// sidebar, sidebar + separator subtracted otherwise).
func (m *Model) mainWidth() int {
	if m.width < sideMinWindow {
		return 0 // no wrapping; the terminal clips
	}
	return max(m.width-sideWidth-1, 20)
}

// mainView renders the conversation pane: banner, todo panel, transcript,
// spinner tree, decision box, composer, completion menu, and status line —
// hard-wrapped to the pane width when the sidebar is visible (width 0 = full
// width, no wrapping).
func (m *Model) mainView(width int) string {
	var b strings.Builder
	// wrap hard-wraps one styled fragment (lipgloss wrapping is ANSI-aware);
	// boxw is the inner width of a bordered box inside the pane.
	boxw := 0
	if width > 0 {
		boxw = max(width-2, 10)
	}
	wrap := func(s string, w int) string {
		if w <= 0 {
			return s
		}
		return lipgloss.NewStyle().Width(w).Render(s)
	}

	if len(m.lines) == 0 {
		for _, line := range m.bannerLines() {
			b.WriteString(line)
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if len(m.todos) > 0 {
		b.WriteString(boldDimStyle.Render("✻ Todo list") + "\n")
		for _, t := range m.todos {
			mark := " "
			switch t.Status {
			case "in_progress":
				mark = ">"
			case "completed":
				mark = "x"
			case "cancelled":
				mark = "-"
			}
			text := t.Content
			if t.ActiveForm != "" {
				text = t.ActiveForm
			}
			b.WriteString(wrap(dimStyle.Render("  ["+mark+"] "+text), width) + "\n")
		}
		b.WriteString("\n")
	}

	for _, line := range m.viewport.Visible() {
		b.WriteString(wrap(line, width))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	if m.running || len(m.inFlight) > 0 {
		frame := m.spinner.View()
		if len(m.inFlight) > 0 {
			for _, name := range m.inFlight {
				b.WriteString(dimStyle.Render(frame+" "+name) + "\n")
			}
		} else {
			b.WriteString(dimStyle.Render(frame+" thinking…") + "\n")
		}
	}
	if m.pending != nil {
		title := boldDimStyle.Render("⏵ awaiting your decision")
		body := m.pendingPrompt()
		var hint string
		if questions, isAsk := m.currentQuestions(); isAsk {
			if m.askIdx < len(questions) && len(questions[m.askIdx].Options) > 0 {
				if questions[m.askIdx].MultiSelect {
					hint = dimStyle.Render("↑↓ move · space toggle · enter confirm · esc skip")
				} else {
					hint = dimStyle.Render("↑↓ select · enter confirm · esc skip")
				}
			} else {
				hint = m.renderInput()
			}
		} else {
			hint = dimStyle.Render("←→ select · enter = highlighted (deny) · y allow · n / esc deny")
		}
		if m.draftHeld {
			body += dimStyle.Render("draft (restored after): "+m.draft) + "\n"
		}
		b.WriteString(boxStyle.Render(wrap(title+"\n"+body+hint, boxw)))
		b.WriteString("\n")
	}
	if n := len(m.pendingSteers); n > 0 {
		label := fmt.Sprintf("◆ steering (%d): %s", n, summarize(m.pendingSteers[n-1]))
		b.WriteString(dimStyle.Render(label) + dimStyle.Render(" · esc-esc sends now") + "\n")
	}
	content := promptStyle.Render("❯ ") + m.renderInput()
	hints := "! bash · / commands & skills · @ agents · ctrl+b sidebar · pgup/pgdn scroll"
	if m.running {
		hints = "esc-esc interrupt & send now · enter steers this turn · pgup/pgdn scroll"
	}
	if m.hint != "" {
		hints = m.hint
	}
	b.WriteString(boxStyle.Render(wrap(content+"\n"+dimStyle.Render(hints), boxw)))
	b.WriteString("\n")
	const col = 18 // entry-name column width
	menu := m.allSuggestions(m.input)
	lastGroup := ""
	for i, c := range menu {
		if c.group != "" && c.group != lastGroup {
			lastGroup = c.group
			b.WriteString(boldDimStyle.Render("  "+c.group) + "\n")
		}
		name := padRight(c.name, col)
		if i == m.sel {
			b.WriteString(selStyle.Render("  "+name) + selDescStyle.Render("  "+c.desc) + "\n")
		} else {
			b.WriteString(dimStyle.Render("  "+name+"  "+c.desc) + "\n")
		}
	}
	model, mode := m.cfg.Model, m.cfg.PermissionMode
	if m.console != nil {
		live := m.console.Cfg()
		model, mode = live.Model, live.PermissionMode
	}
	status := fmt.Sprintf("model=%s · mode=%s", model, mode)
	if m.agent != nil {
		if g := m.agent.Goal(); g != nil {
			status += fmt.Sprintf(" · goal[%s] %s", g.Status, goalFooter(g))
		}
	}
	if VimMode() {
		if m.vimInsert {
			status += " · vim: INSERT"
		} else {
			status += " · vim: NORMAL"
		}
	}
	if seg := ctxFooter(m.ctxInfo); seg != "" {
		// The ctx segment styles itself (semantic threshold colors), so it
		// joins after the dim render instead of under it.
		status = dimStyle.Render(status) + " · " + seg
	} else {
		status = dimStyle.Render(status)
	}
	b.WriteString(wrap(status, width))
	b.WriteString("\n")
	return b.String()
}

// renderInput renders the input with a block cursor at m.cursor.
func (m *Model) renderInput() string {
	if m.cursor >= len(m.input) {
		return m.input + cursorStyle.Render(" ")
	}
	return m.input[:m.cursor] + cursorStyle.Render(m.input[m.cursor:m.cursor+1]) + m.input[m.cursor+1:]
}
