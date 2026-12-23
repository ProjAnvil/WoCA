package console

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// Given a console whose ApplyTheme hook is unset, then working, then
// failing, When /theme lists and switches palettes, Then the bare command
// lists the palette, switching without a hook degrades with a
// not-available error, a working hook applies the palette live, and a
// failing hook surfaces its error.
func TestThemeCommand(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)

	// No args: palette listing.
	res, err := c.Execute(t.Context(), "theme", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dark", "light", "high-contrast", "mono"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("theme list missing %q:\n%s", want, res.Output)
		}
	}

	// Without a TUI hook, switching degrades with a helpful error.
	if _, err := c.Execute(t.Context(), "theme", []string{"dark"}, &Session{}); err == nil ||
		!strings.Contains(err.Error(), "not available") {
		t.Fatalf("theme without ApplyTheme = %v", err)
	}

	// With the hook wired the palette is applied live.
	applied := ""
	c.deps.ApplyTheme = func(name string) error { applied = name; return nil }
	res, err = c.Execute(t.Context(), "theme", []string{"light"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if applied != "light" || !strings.Contains(res.Output, "theme set to light") {
		t.Fatalf("apply = %q out=%q", applied, res.Output)
	}

	// A failing hook surfaces its error.
	c.deps.ApplyTheme = func(name string) error { return errors.New("no such palette") }
	if _, err := c.Execute(t.Context(), "theme", []string{"neon"}, &Session{}); err == nil {
		t.Fatal("ApplyTheme error should surface")
	}
}

// Given a console whose vim toggle is unset and then wired, When /vim
// runs repeatedly, Then it first reports not available and afterwards
// flips between vim mode on and off.
func TestVimCommand(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)

	// Without the TUI toggle: helpful message, not an error.
	res, err := c.Execute(t.Context(), "vim", nil, &Session{})
	if err != nil || !strings.Contains(res.Output, "not available") {
		t.Fatalf("vim without toggle = %q, %v", res.Output, err)
	}

	// Each call flips the mode and reports the new state.
	on := false
	c.deps.SetVimModeToggle = func() bool { on = !on; return on }
	res, err = c.Execute(t.Context(), "vim", nil, &Session{})
	if err != nil || !strings.Contains(res.Output, "vim input mode on") {
		t.Fatalf("vim on = %q, %v", res.Output, err)
	}
	res, err = c.Execute(t.Context(), "vim", nil, &Session{})
	if err != nil || !strings.Contains(res.Output, "vim input mode off") {
		t.Fatalf("vim off = %q, %v", res.Output, err)
	}
}

// Given a console, When /keybindings runs bare, Then it renders the
// bindings grouped by mode (composer, input, session) with their chords.
func TestKeybindingsCommand(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	res, err := c.Execute(t.Context(), "keybindings", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"keybindings:", "composer", "ctrl+j", "ctrl+g", "input", "session", "vim mode", "esc"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("keybindings missing %q:\n%s", want, res.Output)
		}
	}
}

// Given a console with a keybindings path, When "keybindings open" runs,
// Then it names the config path and the file is created.
func TestKeybindingsCommandOpenCreatesConfig(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	res, err := c.Execute(t.Context(), "keybindings", []string{"open"}, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, c.deps.KeybindingsPath) {
		t.Fatalf("open output missing config path: %q", res.Output)
	}
	if _, err := os.Stat(c.deps.KeybindingsPath); err != nil {
		t.Fatalf("open did not create the config file: %v", err)
	}
}

// Given a malformed keybindings config file, When /keybindings runs
// bare, Then it warns and falls back to defaults instead of erroring.
func TestKeybindingsCommandReportsMalformedConfig(t *testing.T) {
	c, _, _ := newTestConsole(t, nil)
	if err := os.WriteFile(c.deps.KeybindingsPath, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := c.Execute(t.Context(), "keybindings", nil, &Session{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "using defaults") {
		t.Fatalf("malformed config should fall back to defaults with a warning: %q", res.Output)
	}
}
