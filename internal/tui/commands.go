// commands.go is the TUI's slash-command layer: the command table, the
// suggestion matcher, dispatch (console commands vs chat) and the
// submit path that assembles the run history.
package tui

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/projanvil/woca/internal/console"
	"github.com/projanvil/woca/internal/repl"
)

// handleCommand processes slash commands; returns (true, cmd) when the input
// was a command (so it is not sent to the agent) — cmd may start a run when
// the command hands back a prompt (/init). Returns (false, nil) for plain
// prompts.
func (m *Model) handleCommand(text string) (bool, tea.Cmd) {
	rest, ok := strings.CutPrefix(text, "/")
	if !ok {
		return false, nil
	}
	if m.console == nil {
		if text == "/help" {
			m.write("Commands: /help /exit /quit (attach a console for the full set)\n")
			return true, nil
		}
		return false, nil
	}
	parts := strings.Fields(rest)
	if len(parts) == 0 {
		return false, nil
	}
	// A compaction is rewriting the live history off the loop; any other
	// command touching it would race the rewrite — wait it out.
	if m.compacting {
		m.hint = "still compacting the context"
		return true, nil
	}
	// /compact blocks on a streaming summarizer call — potentially a minute.
	// Like an agent turn it runs off the Update loop, a dim status line
	// holding its place until compactDoneMsg applies the outcome.
	if parts[0] == "compact" {
		return true, m.startCompact(parts[1:])
	}
	session := &console.Session{History: m.history}
	res, err := m.console.Execute(context.Background(), parts[0], parts[1:], session)
	if err != nil {
		m.systemLine("Error: " + err.Error() + "\n")
		return true, nil
	}
	m.history = session.History
	if res.Clear {
		m.lines = nil
		m.cur = ""
		m.blocks = nil
		m.reviewFolded = map[int]bool{}
		m.viewport.SetLines(nil)
	}
	if res.Output != "" {
		m.systemLine(res.Output)
	}
	if res.Prompt != "" {
		return true, m.submit(res.Prompt)
	}
	// /goal set and /goal resume (or any command, really) may have left an
	// active idle goal — kick the loop.
	return true, m.maybeKickGoal()
}

// compactDoneMsg carries the outcome of the asynchronous /compact command:
// the session with its rewritten history, and the command's result.
type compactDoneMsg struct {
	session *console.Session
	res     console.Result
	err     error
}

// startCompact runs /compact off the Update loop: ForceCompact blocks on a
// streaming summarizer call — potentially a minute — and the UI must keep
// rendering meanwhile (the run goroutines' channel idiom). A dim status
// line holds the command's place; Update's compactDoneMsg branch applies
// the rewritten history and prints the result line. Submission and session
// switching wait it out (the enter key and sidebarBusy) so nothing races
// the history rewrite.
func (m *Model) startCompact(args []string) tea.Cmd {
	if m.running {
		m.hint = "finish or interrupt the running turn first (esc-esc)"
		return nil
	}
	m.compacting = true
	m.write(dimStyle.Render("· compacting context…") + "\n")
	ch := make(chan tea.Msg, 1)
	session := &console.Session{History: m.history}
	go func() {
		res, err := m.console.Execute(context.Background(), "compact", args, session)
		ch <- compactDoneMsg{session: session, res: res, err: err}
		close(ch)
	}()
	return readCmd(ch)
}

// submit appends a user message and starts one agent run.
func (m *Model) submit(text string) tea.Cmd {
	runHistory, err := m.historyForPrompt(text)
	if err != nil {
		m.input = text
		m.cursor = len(text)
		m.systemLine("Error: " + err.Error() + "\n")
		return nil
	}
	m.write(userStyle.Render("❯ "+text) + "\n")
	m.appendUserBlock(text)
	m.history = append(m.history, messages.Human(text))
	m.running = true
	m.lastPrompt = text
	m.refreshCompletions()
	return m.runWithHistory(runHistory)
}

// knownCommand reports whether name is in the console command table.
func (m *Model) knownCommand(name string) bool {
	if m.console == nil {
		return name == "help"
	}
	for _, c := range console.Commands() {
		if c.Name == name {
			return true
		}
	}
	return false
}

// isSkillName reports whether name matches a loaded skill, making a
// `/skill-name` line a Skill-tool turn instead of a console command.
func (m *Model) isSkillName(name string) bool {
	if m.agent == nil {
		return false
	}
	for _, s := range m.agent.SkillsIn(context.Background()) {
		if s.Name == name {
			return true
		}
	}
	return false
}

// runShellLine executes one `!command` line, echoes the output into the
// transcript, and feeds it to the conversation (the model sees the same
// [shell] message shape as the line REPL).
func (m *Model) runShellLine(command string) {
	out := repl.RunShell(command)
	m.systemLine("$ " + command + "\n" + out + "\n")
	m.history = append(m.history, messages.Human(repl.ShellFeed(command, out)))
}

// remember appends a submitted line to the input history (deduplicated).
func (m *Model) remember(text string) {
	if len(m.inputHist) == 0 || m.inputHist[len(m.inputHist)-1] != text {
		m.inputHist = append(m.inputHist, text)
	}
	m.histIdx = len(m.inputHist)
}

// command is one completion entry with its description and menu group
// (commands, skills, or agents).
type command struct {
	name  string
	desc  string
	group string
}

// slashCommands is the completion table, derived from the console command
// registry so the two never drift.
var slashCommands = func() []command {
	var out []command
	for _, c := range console.Commands() {
		out = append(out, command{name: "/" + c.Name, desc: c.Description, group: groupCommands})
	}
	return out
}()

// suggestions returns slash commands matching the current input prefix.
func suggestions(input string) []command {
	if !strings.HasPrefix(input, "/") {
		return nil
	}
	prefix := strings.ToLower(input)
	var out []command
	for _, c := range slashCommands {
		if strings.HasPrefix(strings.ToLower(c.name), prefix) {
			out = append(out, c)
		}
	}
	return out
}
