// editor.go is the external-editor flow: opening $EDITOR on the draft
// in a terminal session and applying the edited result back into the
// input.
package tui

import (
	"os"
	"os/exec"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// editorResult carries the outcome of a `ctrl+g` $VISUAL/$EDITOR session.
type editorResult struct {
	content string
	err     error
}

// openEditorCmd opens the current draft in $VISUAL (falling back to
// $EDITOR) via a suspended subprocess. It returns nil, setting a
// non-destructive hint, when neither variable is set or the draft cannot be
// staged to a temp file.
func (m *Model) openEditorCmd() tea.Cmd {
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		m.hint = "set $VISUAL or $EDITOR to edit the draft externally"
		return nil
	}
	f, err := os.CreateTemp("", "woca-draft-*.md")
	if err != nil {
		m.hint = "ctrl+g: " + err.Error()
		return nil
	}
	path := f.Name()
	if _, err := f.WriteString(m.input); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		m.hint = "ctrl+g: " + err.Error()
		return nil
	}
	_ = f.Close()
	cmd := exec.Command(editor, path)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() { _ = os.Remove(path) }()
		if err != nil {
			return editorResult{err: err}
		}
		content, rerr := os.ReadFile(path)
		if rerr != nil {
			return editorResult{err: rerr}
		}
		return editorResult{content: strings.TrimSuffix(string(content), "\n")}
	})
}

// applyEditorResult replaces the draft with the editor's output on success;
// on failure the original draft is untouched and the error surfaces as a
// hint.
func (m *Model) applyEditorResult(r editorResult) {
	if r.err != nil {
		m.hint = "ctrl+g: " + r.err.Error()
		return
	}
	m.input = r.content
	m.cursor = len(m.input)
}
