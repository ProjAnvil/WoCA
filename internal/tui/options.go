// options.go carries the TUI package's public entry: the Option pattern
// (console, settings store, session dir) and the Run driver that boots
// the bubbletea program.
package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/session"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// Option customizes the TUI at startup.
type Option func(*Model)

// WithConsole attaches the shared console command layer.
func WithConsole(c *console.Console) Option {
	return func(m *Model) { m.console = c }
}

// WithSettingsStore enables the per-run debug-log dynamic refresh (toggles
// made in other processes apply to this TUI on its next run).
func WithSettingsStore(st *settingsstore.Store) Option {
	return func(m *Model) { m.settings = st }
}

// WithSessionDir points the session sidebar at the shared session store
// (<session.DefaultDir>/sessions by default in cmd/woca): the sidebar lists
// and persists the same sessions the web UI serves. Without it persistence
// is disabled and the sidebar shows only the new-chat entry. The active
// session id is minted here (it materializes on disk at the first save).
func WithSessionDir(dir string) Option {
	return func(m *Model) {
		m.sess = &sessionMgr{dir: dir, id: session.NewID(), workspace: m.cfg.WorkDir}
		m.refreshSidebar()
	}
}

// Run starts the TUI program and blocks until it exits. On exit the active
// session persists to the shared store one last time (runs already saved
// incrementally; this catches commands like /rename that mutate history
// without a run).
func Run(a *agent.Agent, history []messages.Message, cfg config.Config, version string, opts ...Option) error {
	m := New(a, history, cfg)
	if version != "" {
		m.version = version
	}
	for _, opt := range opts {
		opt(m)
	}
	p := tea.NewProgram(m)
	_, err := p.Run()
	m.saveActiveSession()
	return err
}
