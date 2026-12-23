package console

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/projanvil/langchain-golang/core/messages"
	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/obslog"
	"github.com/projanvil/woca/engine/tools"
	"github.com/projanvil/woca/internal/server"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/webgui"
)

func newObsConsole(t *testing.T) (*Console, *agent.Agent, *obslog.Store) {
	t.Helper()
	obs := obslog.New(filepath.Join(t.TempDir(), "logs"), false)
	model := language.NewFakeChatModel(language.WithResponses(messages.AI("ok")))
	a, err := agent.New(agent.Config{
		Model:          model,
		Registry:       tools.NewRegistry(t.TempDir()),
		SystemPrompt:   "test",
		PermissionMode: config.ModeDefault,
		Obs:            obs,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := settingsstore.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	web := webgui.New(server.Config{Logger: zerolog.Nop()})
	cfg := &config.Config{Model: "test-model", PermissionMode: config.ModeDefault, WorkDir: t.TempDir()}
	return New(Deps{Agent: a, Cfg: cfg, Web: web, Settings: st, Version: "test"}), a, obs
}

// Given a console with an observability store and a settings store, When
// /debug-log reports status, turns on, turns off, and gets an invalid
// value, Then the status reflects each state, on enables the store and
// persists through the settings, off disables it while keeping the store
// attached, and the invalid value errors.
func TestDebugLogCommand(t *testing.T) {
	c, a, obs := newObsConsole(t)
	sess := &Session{}

	res, err := c.Execute(t.Context(), "debug-log", nil, sess)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "debug log: off") {
		t.Fatalf("status = %q", res.Output)
	}

	res, err = c.Execute(t.Context(), "debug-log", []string{"on"}, sess)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "debug log: on") {
		t.Fatalf("on output = %q", res.Output)
	}
	if !obs.Enabled() || !c.DebugLogOn() {
		t.Fatal("store not enabled")
	}
	// Persisted: a fresh Load sees it.
	if re := c.deps.Settings.Load(); !re.DebugLog {
		t.Fatal("debug-log not persisted")
	}

	res, err = c.Execute(t.Context(), "debug-log", []string{"off"}, sess)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Enabled() {
		t.Fatal("store not disabled")
	}
	if re := a.Obs(); re == nil {
		t.Fatal("obs store lost")
	}

	if _, err := c.Execute(t.Context(), "debug-log", []string{"wibble"}, sess); err == nil {
		t.Fatal("invalid value should error")
	}
}
