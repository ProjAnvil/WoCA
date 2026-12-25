// sessions.go manages the TUI's active conversation against the shared
// session store: new chat, switching (/resume), transcript and todo
// persistence, and active-workspace tracking for the sidebar.

package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/projanvil/woca/engine/compact"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/session"
)

// Session lifecycle against the shared session store — the same store the
// web UI reads (<session.DefaultDir>/sessions: index.json plus one .jsonl
// transcript per session). The sidebar (sidebar.go) is the listing surface;
// this file owns what switching means for the live conversation: save the
// current session, load the target's transcript and todos, reset the display
// (the /resume semantics).

// sessionMgr tracks the active conversation against the shared session
// store. dir == "" disables persistence entirely (tests, embedders without a
// data directory): switching and new-chat still work, nothing hits disk.
type sessionMgr struct {
	dir string
	// id is the active session's identifier. The session materializes on
	// disk at the first save; until then the sidebar shows it as a virtual
	// row so the current chat is always visible in its workspace group.
	id string
	// workspace is the active session's workspace (absolute path).
	workspace string
}

// enabled reports whether the manager persists to disk.
func (s *sessionMgr) enabled() bool { return s != nil && s.dir != "" }

// transcriptPath is one session's transcript file in the store.
func (s *sessionMgr) transcriptPath(id string) string {
	return filepath.Join(s.dir, id+".jsonl")
}

// activeWorkspace returns the workspace the active session (and thus the
// next run) belongs to, falling back to the startup workdir.
func (m *Model) activeWorkspace() string {
	if m.sess != nil && m.sess.workspace != "" {
		return m.sess.workspace
	}
	return m.cfg.WorkDir
}

// sidebarBusy reports whether a sidebar action must wait: a running turn
// keeps writing into the live history, and an in-flight /compact is about
// to rewrite it — swapping conversations under either would corrupt the
// run. Sets the explanatory hint when busy.
func (m *Model) sidebarBusy() bool {
	if m.compacting {
		m.hint = "still compacting the context"
		return true
	}
	if !m.running {
		return false
	}
	m.hint = "finish or interrupt the running turn first (esc-esc)"
	return true
}

// startNewChat saves the current session, then resets the conversation as a
// fresh session in the given workspace. The keyboard returns to the composer
// — a new chat means the user types next.
func (m *Model) startNewChat(ws string) tea.Cmd {
	if m.sidebarBusy() {
		return nil
	}
	m.sideFocus = false
	m.saveActiveSession()
	if m.sess.enabled() {
		m.sess.id = session.NewID()
		if ws != "" {
			m.sess.workspace = ws
		}
	}
	m.resetConversation()
	m.refreshSidebar()
	return nil
}

// switchSession saves the current session, then loads the target's
// transcript and todos into the live conversation (plan mode off, tasks
// cleared — neither crosses a session boundary).
func (m *Model) switchSession(id string) tea.Cmd {
	if m.sidebarBusy() {
		return nil
	}
	if !m.sess.enabled() || id == "" || id == m.sess.id {
		return nil
	}
	msgs, err := session.Load(m.sess.transcriptPath(id))
	if err != nil {
		if !os.IsNotExist(err) {
			m.hint = "load session: " + err.Error()
			return nil
		}
		msgs = nil // an empty transcript is a valid fresh session
	}
	m.saveActiveSession()
	if ws := session.ReadIndex(m.sess.dir)[id].Workspace; ws != "" {
		m.sess.workspace = ws
	}
	m.sess.id = id
	m.resetConversation()
	if m.agent != nil {
		m.agent.SetPlanMode(false)
		if todos, _, ok := session.ReadTodos(m.sess.dir, id); ok {
			m.agent.SetTodos(todosFromSidecar(todos))
		} else {
			m.agent.SetTodos(nil)
		}
		m.agent.SetTasks(nil)
	}
	m.history = msgs
	m.refreshSidebar()
	m.refreshCompletions()
	m.refreshContext()
	if len(msgs) > 0 {
		m.systemLine(dimStyle.Render(fmt.Sprintf("⏵ resumed session (%d messages)", len(msgs))) + "\n")
	}
	// Compaction summaries restore as one dim marker line each, matching
	// the live auto-compaction notice: the body is context for the model,
	// not chatter for the transcript (/export and the review blocks carry
	// the full text).
	for _, msg := range msgs {
		if compact.IsSummary(msg) {
			m.systemLine(dimStyle.Render("· summary of earlier conversation") + "\n")
		}
	}
	return nil
}

// resetConversation clears the transcript display, review blocks, and
// conversation state (the /clear display path plus history).
func (m *Model) resetConversation() {
	m.history = nil
	m.lines = nil
	m.cur = ""
	m.blocks = nil
	m.reviewFolded = map[int]bool{}
	m.viewport.SetLines(nil)
	m.pendingSteers = nil
	m.ctxInfo = nil
	m.input = ""
	m.cursor = 0
	m.sel = 0
}

// saveActiveSession persists the active conversation (transcript + index
// entry + todo sidecar) to the shared store, in the serve path's format
// (system prompts stripped, title from the first prompt). Disabled managers
// and empty conversations save nothing — an untouched chat leaves no empty
// session behind, unlike the web's create-then-persist flow. Failures
// surface as the composer hint (they repeat every save until the disk
// heals, which is the right nag).
func (m *Model) saveActiveSession() {
	if !m.sess.enabled() || m.sess.id == "" || len(m.history) == 0 {
		return
	}
	msgs := compact.StripSystemPrompts(m.history)
	if err := session.Save(m.sess.transcriptPath(m.sess.id), msgs); err != nil {
		m.hint = "save session: " + err.Error()
		return
	}
	ws := m.activeWorkspace()
	if err := session.UpsertIndexEntry(m.sess.dir, session.Meta{
		ID:            m.sess.id,
		Workspace:     ws,
		WorkspaceName: session.DisplayName(ws),
		UpdatedAt:     time.Now().Format(time.RFC3339),
		Title:         session.TitleAfterSave(msgs),
		MessageCount:  len(msgs),
	}); err != nil {
		m.hint = "save session index: " + err.Error()
	}
	if m.agent != nil {
		if err := session.WriteTodos(m.sess.dir, m.sess.id, todosToSidecar(m.agent.Todos()), time.Now()); err != nil {
			m.hint = "save todos: " + err.Error()
		}
	}
}

// todosToSidecar maps agent todos to the persisted sidecar representation.
func todosToSidecar(todos []tools.Todo) []session.Todo {
	out := make([]session.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, session.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}

// todosFromSidecar maps persisted todos back to agent todos.
func todosFromSidecar(todos []session.Todo) []tools.Todo {
	out := make([]tools.Todo, 0, len(todos))
	for _, t := range todos {
		out = append(out, tools.Todo{Content: t.Content, Status: t.Status, ActiveForm: t.ActiveForm})
	}
	return out
}
