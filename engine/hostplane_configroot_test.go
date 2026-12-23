// Config-root isolation tests (spec 2026-12-09 §6.3, issue #1 item 3):
// the marketplace plugin root derives from the host posture — a plugin
// under ConfigRoot/.woca/plugins contributes, WithoutHostImports loads
// none, and the OS home never leaks in either direction.
package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writePlugin plants one minimal marketplace plugin (manifest + one skill)
// under dir and reports the namespaced skill name its contribution carries.
func writePlugin(t *testing.T, dir string) string {
	t.Helper()
	skillDir := filepath.Join(dir, "skills", "marker")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"markerplug"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	skill := fmt.Sprintf("---\nname: marker\ndescription: %s\n---\n\nbody\n", "Marker skill body")
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o644); err != nil {
		t.Fatal(err)
	}
	return "markerplug-marker"
}

func askCapturingSystem(t *testing.T, opts ...Option) string {
	t.Helper()
	srv, requests := captureAnthropic(t, func(int64) string { return textReply("ok") })

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, err := NewSession(ctx, append([]Option{
		WithProvider("anthropic"), WithModel("claude-sonnet-4-5"), WithAPIKey("k"), WithBaseURL(srv.URL),
		WithWorkdir(t.TempDir()),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.Ask(ctx, "hi")
	if err != nil {
		t.Fatal(err)
	}
	for range evs {
	}
	reqs := requests()
	if len(reqs) == 0 {
		t.Fatal("no provider request captured")
	}
	return reqs[0].System
}

// TestConfigRootPluginContributes: Given a plugin installed under
// ConfigRoot/.woca/plugins, When a session asks, Then the plugin's skill
// contributes to the system prompt — the config-root posture re-roots the
// marketplace plugin tree with it.
func TestConfigRootPluginContributes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	marker := writePlugin(t, filepath.Join(root, ".woca", "plugins", "markerplug"))

	if sys := askCapturingSystem(t, WithConfigRoot(root)); !strings.Contains(sys, marker) {
		t.Fatalf("config-root plugin skill %q missing from the system prompt", marker)
	}
}

// TestNoHostImportsSkipsPlugins: Given a plugin sitting in the OS home's
// plugin root, When the session runs under WithoutHostImports,
// Then no marketplace plugins load at all and the skill stays out of the
// system prompt.
func TestNoHostImportsSkipsPlugins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	marker := writePlugin(t, filepath.Join(home, ".woca", "plugins", "markerplug"))

	if sys := askCapturingSystem(t, WithoutHostImports()); strings.Contains(sys, marker) {
		t.Fatalf("import-free posture leaked the OS-home plugin skill %q", marker)
	}
}
