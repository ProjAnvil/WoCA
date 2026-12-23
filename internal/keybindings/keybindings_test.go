package keybindings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Given the default binding map, When composer keys are looked up, Then
// ctrl+j maps to the composer newline action, ctrl+g to the composer
// editor, and unbound ctrl+z resolves to empty.
func TestDefaultBindsComposerKeys(t *testing.T) {
	m := Default()
	if got := m.Action("ctrl+j"); got != ActionComposerNewline {
		t.Fatalf("ctrl+j = %q", got)
	}
	if got := m.Action("ctrl+g"); got != ActionComposerEditor {
		t.Fatalf("ctrl+g = %q", got)
	}
	if got := m.Action("ctrl+z"); got != "" {
		t.Fatalf("unbound key = %q, want empty", got)
	}
}

// Given the default binding map, When ctrl+b and its ctrl+r alias are
// looked up, Then both map to the focus-sidebar action.
func TestDefaultBindsPaneToggle(t *testing.T) {
	m := Default()
	if got := m.Action("ctrl+b"); got != ActionFocusSidebar {
		t.Fatalf("ctrl+b = %q", got)
	}
	if got := m.Action("ctrl+r"); got != ActionFocusSidebar {
		t.Fatalf("ctrl+r alias = %q", got)
	}
}

// Given a default map and an override binding ctrl+p, When Apply runs and
// lookups follow, Then ctrl+p resolves to the override and lookups are
// normalized (case and surrounding space do not matter).
func TestOverrideReplacesDefaultAction(t *testing.T) {
	m := Default()
	m.Apply(map[string]string{"ctrl+p": ActionComposerNewline})
	if got := m.Action("ctrl+p"); got != ActionComposerNewline {
		t.Fatal(got)
	}
	// Normalization: case and surrounding space don't matter.
	if got := m.Action("  Ctrl+P  "); got != ActionComposerNewline {
		t.Fatalf("normalized lookup = %q", got)
	}
}

// Given no keybindings file on disk, When Load runs, Then it succeeds and
// the default bindings are active.
func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	m, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Action("ctrl+j"); got != ActionComposerNewline {
		t.Fatalf("ctrl+j = %q", got)
	}
}

// Given a config file with a valid ctrl+p override, When Load runs, Then
// the override applies and unrelated defaults survive.
func TestLoadAppliesValidOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keybindings.json")
	if err := os.WriteFile(path, []byte(`{"ctrl+p":"composer:newline"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Action("ctrl+p"); got != ActionComposerNewline {
		t.Fatalf("ctrl+p = %q", got)
	}
	// Defaults survive alongside the override.
	if got := m.Action("ctrl+g"); got != ActionComposerEditor {
		t.Fatalf("ctrl+g = %q", got)
	}
}

// Given a config file mapping a key to an unknown action, When Load runs,
// Then it errors with "unknown action", the overridden key stays unbound,
// and the remaining defaults stay intact.
func TestLoadRejectsUnknownActionFallsBackToDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keybindings.json")
	if err := os.WriteFile(path, []byte(`{"ctrl+p":"nonsense"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("err = %v", err)
	}
	if got := m.Action("ctrl+p"); got != "" {
		t.Fatalf("ctrl+p should stay unbound after fallback, got %q", got)
	}
	if got := m.Action("ctrl+j"); got != ActionComposerNewline {
		t.Fatalf("defaults should remain intact: ctrl+j=%q", got)
	}
}

// Given a malformed config file, When Load runs, Then it errors and the
// default bindings remain intact.
func TestLoadRejectsMalformedJSONFallsBackToDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keybindings.json")
	if err := os.WriteFile(path, []byte(`not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := Load(path)
	if err == nil {
		t.Fatal("want error")
	}
	if got := m.Action("ctrl+g"); got != ActionComposerEditor {
		t.Fatalf("defaults should remain intact: ctrl+g=%q", got)
	}
}

// Given a path whose parent dir does not exist, When EnsureFile runs and
// then runs again, Then the config file is created and the second call is
// an idempotent no-op.
func TestEnsureFileCreatesConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "keybindings.json")
	if err := EnsureFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	// Idempotent: a second call over an existing file is a no-op.
	if err := EnsureFile(path); err != nil {
		t.Fatal(err)
	}
}
