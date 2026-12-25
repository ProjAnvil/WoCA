package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/internal/keybindings"
	"github.com/projanvil/woca/internal/session"
)

// newSidebarModel builds a TUI model whose session store points at an
// isolated temp directory (the shared store seam, hermetic).
func newSidebarModel(t *testing.T, responses ...messages.Message) *Model {
	t.Helper()
	a := newFakeAgent(t, responses...)
	cfg := config.Config{WorkDir: t.TempDir()}
	dir := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := New(a, nil, cfg)
	WithSessionDir(dir)(m)
	return m
}

// Given one completed run, When runDone persists the active session, Then
// the transcript is on disk, the index entry carries workspace, title,
// and message count, and the refreshed sidebar lists the saved row.
func TestRunDonePersistsActiveSession(t *testing.T) {
	m := newSidebarModel(t, messages.AI("answer"))
	id := m.sess.id
	m.input = "first prompt"
	mm, _ := m.Update(key("enter"))
	m = drainUntilDone(t, mm.(*Model), m.ch)

	msgs, err := session.Load(filepath.Join(m.sess.dir, id+".jsonl"))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("transcript = %d msgs, err=%v (want 2)", len(msgs), err)
	}
	index := session.ReadIndex(m.sess.dir)
	meta, ok := index[id]
	if !ok {
		t.Fatalf("index missing the active session: %+v", index)
	}
	if meta.Workspace != m.cfg.WorkDir || meta.Title != "first prompt" || meta.MessageCount != 2 {
		t.Fatalf("index meta = %+v", meta)
	}
	// The sidebar now lists the saved session (no more virtual row).
	found := false
	for _, r := range m.sideRows {
		if r.kind == sideSession && r.id == id && r.title == "first prompt" && r.active {
			found = true
		}
	}
	if !found {
		t.Fatalf("sidebar missing the saved active row: %+v", m.sideRows)
	}
}

// Given a chat with history, When enter starts a new chat from the
// sidebar's new-chat row, Then the conversation resets under a fresh id
// in the same workspace, the old session persisted with its title, and
// the fresh session is the active row.
func TestNewChatSavesAndResets(t *testing.T) {
	m := newSidebarModel(t)
	oldID := m.sess.id
	m.history = []messages.Message{messages.Human("hello"), messages.AI("hi")}
	m.refreshSidebar()

	m.sideFocus = true
	m.sideSel = 0 // the new-chat row
	mm, _ := m.Update(key("enter"))
	m = mm.(*Model)

	if m.sess.id == oldID || m.sess.id == "" {
		t.Fatalf("new chat must mint a fresh id, got %q", m.sess.id)
	}
	if m.sess.workspace != m.cfg.WorkDir {
		t.Fatalf("new chat workspace = %q, want the active workspace", m.sess.workspace)
	}
	if len(m.history) != 0 || len(m.lines) != 0 || len(m.blocks) != 0 {
		t.Fatalf("conversation must reset: history=%d lines=%d blocks=%d", len(m.history), len(m.lines), len(m.blocks))
	}
	// The old session persisted to the store.
	index := session.ReadIndex(m.sess.dir)
	if meta, ok := index[oldID]; !ok || meta.Title != "hello" {
		t.Fatalf("old session not persisted: %+v", index)
	}
	// The fresh session is the sidebar's active virtual row.
	activeSeen := false
	for _, r := range m.sideRows {
		if r.kind == sideSession && r.active {
			if r.id != m.sess.id {
				t.Fatalf("active row = %q, want %q", r.id, m.sess.id)
			}
			activeSeen = true
		}
	}
	if !activeSeen {
		t.Fatalf("sidebar missing the new active row: %+v", m.sideRows)
	}
}

// Given a running turn, When startNewChat fires, Then the switch seam
// refuses, the session id stays, and a hint explains the block.
func TestNewChatBlockedWhileRunning(t *testing.T) {
	m := newSidebarModel(t)
	m.running = true
	oldID := m.sess.id
	cmd := m.startNewChat(m.cfg.WorkDir)
	if cmd != nil || m.sess.id != oldID {
		t.Fatalf("new chat must be blocked while running (id=%q cmd=%v)", m.sess.id, cmd)
	}
	if m.hint == "" {
		t.Fatal("blocked new chat must explain itself")
	}
}

// Given a running turn, When switchSession fires, Then the switch is
// blocked and the session stays.
func TestSwitchSessionBlockedWhileRunning(t *testing.T) {
	m := newSidebarModel(t)
	m.running = true
	cmd := m.switchSession("sess-other")
	if cmd != nil || m.sess.id == "sess-other" {
		t.Fatal("switch must be blocked while running")
	}
}

// Given a saved target session with a todo sidecar and a current session
// with history, When switchSession switches onto the target, Then the
// target transcript and todos restore, plan mode resets, the abandoned
// session persisted first, and the active id moves.
func TestSwitchSessionSavesCurrentAndRestoresTodos(t *testing.T) {
	m := newSidebarModel(t)
	dir := m.sess.dir
	// A saved target session with a todo sidecar.
	target := "sess-target"
	msgs := []messages.Message{messages.Human("target prompt"), messages.AI("target answer")}
	if err := session.Save(filepath.Join(dir, target+".jsonl"), msgs); err != nil {
		t.Fatal(err)
	}
	if err := session.UpsertIndexEntry(dir, session.Meta{
		ID: target, Workspace: m.cfg.WorkDir, WorkspaceName: session.DisplayName(m.cfg.WorkDir),
		UpdatedAt: "2026-01-01T00:00:00Z", Title: "target prompt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.WriteTodos(dir, target, []session.Todo{{Content: "todo one", Status: "in_progress"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.history = []messages.Message{messages.Human("current prompt")}

	if cmd := m.switchSession(target); cmd != nil {
		t.Fatalf("switch returned a command: %v", cmd)
	}
	if len(m.history) != 2 || m.history[0].Content != "target prompt" {
		t.Fatalf("history = %+v", m.history)
	}
	todos := m.agent.Todos()
	if len(todos) != 1 || todos[0].Content != "todo one" {
		t.Fatalf("todos not restored: %+v", todos)
	}
	if m.agent.PlanMode() {
		t.Fatal("plan mode must reset on switch")
	}
	// The abandoned session persisted before the switch.
	index := session.ReadIndex(dir)
	if _, ok := index[m.sess.id]; !ok {
		t.Fatalf("current session not saved on switch: %+v", index)
	}
	if m.sess.id != target {
		t.Fatalf("active id = %q, want %q", m.sess.id, target)
	}
}

// Given a restored session whose history holds compaction summaries,
// When the transcript renders,
// Then each summary shows as one dim marker line, its body staying out of
// the transcript, matching the live auto-compaction notice.
func TestSwitchSessionRendersRestoredSummariesAsMarkerLines(t *testing.T) {
	m := newSidebarModel(t)
	dir := m.sess.dir
	target := "sess-with-summary"
	msgs := []messages.Message{
		messages.System("<summary of earlier conversation>\nthe user asked about the build"),
		messages.Human("later question"), messages.AI("later answer"),
	}
	if err := session.Save(filepath.Join(dir, target+".jsonl"), msgs); err != nil {
		t.Fatal(err)
	}
	if err := session.UpsertIndexEntry(dir, session.Meta{
		ID: target, Workspace: m.cfg.WorkDir, WorkspaceName: session.DisplayName(m.cfg.WorkDir),
		UpdatedAt: "2026-01-01T00:00:00Z", Title: "later question",
	}); err != nil {
		t.Fatal(err)
	}

	if cmd := m.switchSession(target); cmd != nil {
		t.Fatalf("switch returned a command: %v", cmd)
	}
	m.flush()
	joined := strings.Join(m.lines, "\n")
	if !strings.Contains(joined, "· summary of earlier conversation") {
		t.Fatalf("transcript missing the summary marker line:\n%s", joined)
	}
	// A collapsed marker only: the body never prints.
	if strings.Contains(joined, "the user asked about the build") {
		t.Fatalf("the summary body must stay collapsed:\n%s", joined)
	}
	if got := m.history[0]; got.Content != msgs[0].Content {
		t.Fatalf("the summary must restore into the history verbatim: %+v", got)
	}
}

// Given an untouched chat with no history, When saveActiveSession runs,
// Then nothing is written to disk (no transcript, no index entry).
func TestSaveActiveSessionSkipsEmptyConversations(t *testing.T) {
	m := newSidebarModel(t)
	m.saveActiveSession()
	if _, err := os.Stat(filepath.Join(m.sess.dir, m.sess.id+".jsonl")); !os.IsNotExist(err) {
		t.Fatal("empty conversation must not persist a transcript")
	}
	if len(session.ReadIndex(m.sess.dir)) != 0 {
		t.Fatal("empty conversation must not persist an index entry")
	}
}

// Given workspaces with sessions updated at different times, When the
// sidebar builds its tree, Then groups order by their newest session with
// sessions newest first, and collapsing a header hides its sessions while
// the header stays under the cursor.
func TestSidebarWorkspaceGrouping(t *testing.T) {
	m := newSidebarModel(t)
	dir := m.sess.dir
	write := func(id, ws, updated string) {
		if err := session.UpsertIndexEntry(dir, session.Meta{
			ID: id, Workspace: ws, WorkspaceName: session.DisplayName(ws), UpdatedAt: updated, Title: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	write("old-ws", "/tmp/older", "2026-01-01T00:00:00Z")
	write("new-ws", "/tmp/newer", "2026-06-01T00:00:00Z")
	write("mid-ws-a", "/tmp/mid", "2026-03-01T00:00:00Z")
	write("mid-ws-b", "/tmp/mid", "2026-04-01T00:00:00Z")
	m.refreshSidebar()

	var got []sideRowKind
	var names []string
	for _, r := range m.sideRows {
		got = append(got, r.kind)
		if r.kind == sideWorkspace {
			names = append(names, r.wsName)
		}
	}
	// newest-first groups: the active virtual group first, then newer, mid
	// (April before March), older; within mid, the April session precedes
	// March.
	wantKinds := []sideRowKind{sideNewChat, sideWorkspace, sideSession, sideWorkspace, sideSession, sideWorkspace, sideSession, sideSession, sideWorkspace, sideSession}
	if len(got) != len(wantKinds) {
		t.Fatalf("rows = %+v", m.sideRows)
	}
	for i, k := range wantKinds {
		if got[i] != k {
			t.Fatalf("row %d kind = %d, want %d (rows=%+v)", i, got[i], k, m.sideRows)
		}
	}
	// Collapse the first workspace header: its sessions hide, count shows.
	for i, r := range m.sideRows {
		if r.kind == sideWorkspace {
			m.sideCollapsed[r.ws] = true
			m.sideSel = i
			break
		}
	}
	m.refreshSidebar()
	if r := m.sideRowAt(m.sideSel); r == nil || r.kind != sideWorkspace || r.title == "" {
		t.Fatalf("collapsed header must stay under the cursor: %+v", m.sideRows)
	}
	for _, r := range m.sideRows {
		if r.kind == sideSession && m.sideCollapsed[r.ws] {
			t.Fatalf("collapsed workspace still lists sessions: %+v", m.sideRows)
		}
	}
}

// Given a focused sidebar, When a printable key arrives, Then the focus
// hands back to the composer and the key lands in the input line.
func TestSidebarTypingReleasesFocus(t *testing.T) {
	m := newSidebarModel(t)
	m.sideFocus = true
	mm, cmd := m.Update(key("a"))
	m = mm.(*Model)
	if m.sideFocus {
		t.Fatal("typing must release the sidebar focus")
	}
	if m.input != "a" || cmd != nil {
		t.Fatalf("typing must reach the composer: input=%q cmd=%v", m.input, cmd)
	}
}

// Given default and overridden keybindings, When ctrl+b, the ctrl+r
// alias, and a rebound f2 toggle the panes, Then ctrl+b toggles both
// ways, the alias still works, an unbound chord does nothing, and the
// user override takes effect.
func TestPaneToggleShortcut(t *testing.T) {
	m := newSidebarModel(t)

	// ctrl+b focuses the sidebar; ctrl+b again releases it.
	m = press(m, ctrlKey("ctrl+b"))
	if !m.sideFocus {
		t.Fatal("ctrl+b must focus the sidebar")
	}
	m = press(m, ctrlKey("ctrl+b"))
	if m.sideFocus {
		t.Fatal("ctrl+b must release the sidebar")
	}

	// The legacy alias still toggles from the composer and from the sidebar.
	m = press(m, ctrlKey("ctrl+r"))
	if !m.sideFocus {
		t.Fatal("ctrl+r must still focus the sidebar")
	}
	m = press(m, ctrlKey("ctrl+r"))
	if m.sideFocus {
		t.Fatal("ctrl+r must still release the sidebar")
	}

	// A rebound chord (keybindings override) drives the toggle instead.
	keys := keybindings.Default()
	keys.Apply(map[string]string{"ctrl+b": "", "f2": keybindings.ActionFocusSidebar})
	m.keys = keys
	m = press(m, ctrlKey("ctrl+b"))
	if m.sideFocus {
		t.Fatal("unbound ctrl+b must not toggle the sidebar")
	}
	m = press(m, tea.KeyMsg{Type: tea.KeyF2})
	if !m.sideFocus {
		t.Fatal("rebound f2 must focus the sidebar")
	}
}
