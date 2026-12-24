// vim.go implements the input's vim-mode key handling (word motions in
// normal mode) — the modal editing layer over the composer.
package tui

import tea "github.com/charmbracelet/bubbletea"

// vimKey handles one keystroke in vim normal mode. It reports whether the
// key was consumed; enter and unrecognized printable keys fall through to
// the caller's standard handling.
func (m *Model) vimKey(msg tea.KeyMsg) bool {
	s := msg.String()
	if m.vimPendingD && s != "d" {
		m.vimPendingD = false
	}
	switch s {
	case "i":
		m.vimInsert = true
	case "a":
		m.vimInsert = true
		if m.cursor < len(m.input) {
			m.cursor++
		}
	case "A":
		m.vimInsert = true
		m.cursor = len(m.input)
	case "h":
		if m.cursor > 0 {
			m.cursor--
		}
	case "l":
		if m.cursor < len(m.input) {
			m.cursor++
		}
	case "0":
		m.cursor = 0
	case "$":
		m.cursor = len(m.input)
	case "w":
		m.cursor = vimWordForward(m.input, m.cursor)
	case "b":
		m.cursor = vimWordBackward(m.input, m.cursor)
	case "x":
		if m.cursor < len(m.input) {
			m.input = m.input[:m.cursor] + m.input[m.cursor+1:]
		}
	case "D":
		m.input = m.input[:m.cursor]
	case "d":
		if m.vimPendingD {
			m.input = ""
			m.cursor = 0
			m.vimPendingD = false
		} else {
			m.vimPendingD = true
		}
	case "esc":
		// already normal mode
	case "backspace":
		if m.cursor > 0 {
			m.cursor--
		}
	case "delete":
		if m.cursor < len(m.input) {
			m.input = m.input[:m.cursor] + m.input[m.cursor+1:]
		}
	default:
		// Unknown single runes are consumed silently (normal mode never
		// types); multi-key combos (ctrl/arrow/enter) fall through to the
		// standard handling.
		return len(msg.Runes) == 1 && msg.Type == tea.KeyRunes
	}
	return true
}

// vimWordForward moves the cursor to the start of the next word.
func vimWordForward(s string, pos int) int {
	i := pos
	for i < len(s) && !isWordBreak(s[i]) {
		i++
	}
	for i < len(s) && isWordBreak(s[i]) {
		i++
	}
	return i
}

// vimWordBackward moves the cursor to the start of the previous word.
func vimWordBackward(s string, pos int) int {
	i := pos
	for i > 0 && isWordBreak(s[i-1]) {
		i--
	}
	for i > 0 && !isWordBreak(s[i-1]) {
		i--
	}
	return i
}

func isWordBreak(c byte) bool { return c == ' ' || c == '\t' }
