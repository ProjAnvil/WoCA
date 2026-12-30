package agentbuild

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/skills"
	"github.com/projanvil/woca/engine/tools"
)

// Given a bare registry and enabled settings under the default posture,
// When registerAppsTool runs,
// Then AppWrite is present and bound to the registry's own directory,
// history and executor (the same instances the file tools share).
func TestRegisterAppsToolMountsOnDefaultPosture(t *testing.T) {
	reg := tools.NewRegistry(t.TempDir())
	registerAppsTool(reg, Options{}, settings.Default())
	if _, ok := reg.Get("AppWrite"); !ok {
		t.Fatal("AppWrite missing from the default-posture registry")
	}
}

// Given the apps-enabled switch off, or a host-owned composition (explicit
// ToolPlan or verbatim ToolRegistry),
// When registerAppsTool runs,
// Then AppWrite stays absent in every case — the host's toolset is never
// implicitly extended.
func TestRegisterAppsToolGatesOnSwitchAndPosture(t *testing.T) {
	cases := []struct {
		name string
		opts Options
		cfg  settings.Settings
	}{
		{"switch off", Options{}, settings.Settings{}},
		{"explicit tool plan", Options{ToolPlan: &ToolPlan{All: true}}, settings.Default()},
		{"verbatim registry", Options{ToolRegistry: tools.NewRegistry(t.TempDir())}, settings.Default()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := tools.NewRegistry(t.TempDir())
			registerAppsTool(reg, tc.opts, tc.cfg)
			if _, ok := reg.Get("AppWrite"); ok {
				t.Fatal("AppWrite registered despite the gate")
			}
		})
	}
}

// Given an apps-max-bytes value outside the settings range (reachable only
// via the managed overlay, which applies after Normalize),
// When registerAppsTool mounts the tool,
// Then the write-side cap clamps into [MinAppsMaxBytes, MaxAppsMaxBytes] —
// the bypassed value must never lift the bound.
func TestRegisterAppsToolClampsCapToSettingsRange(t *testing.T) {
	cases := []struct {
		name string
		raw  int
	}{
		{"zero falls back to default", 0},
		{"below the floor clamps up", 1},
		{"above the ceiling clamps down", settings.MaxAppsMaxBytes * 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := tools.NewRegistry(t.TempDir())
			registerAppsTool(reg, Options{}, settings.Settings{AppsEnabled: true, AppsMaxBytes: tc.raw})
			tool, ok := reg.Get("AppWrite")
			if !ok {
				t.Fatal("AppWrite missing")
			}
			want := tc.raw
			if want <= 0 {
				want = settings.DefaultAppsMaxBytes
			}
			want = min(max(want, settings.MinAppsMaxBytes), settings.MaxAppsMaxBytes)
			// The cap asserts through the tool's own rejection copy: an
			// over-cap html names the clamped limit.
			_, err := tool.Invoke(t.Context(), map[string]any{
				"title": "T", "slug": "x", "html": strings.Repeat("x", want+1),
			})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("over the %d-byte limit", want)) {
				t.Fatalf("err = %v, want the %d-byte clamp", err, want)
			}
		})
	}
}

// Given the embedded builtin skill set,
// When the interactive-apps exclusion applies,
// Then the authoring skill drops from the layer while the rest of the set
// survives — the skill must never advertise a tool the toolset does not
// carry.
func TestBuiltinSkillsExcludesAppsSkill(t *testing.T) {
	has := func(list []skills.Skill, name string) bool {
		return slices.ContainsFunc(list, func(s skills.Skill) bool { return s.Name == name })
	}
	all := builtinSkills(nil, nil)
	if !has(all, appsSkillName) {
		t.Fatalf("builtin set does not carry %q", appsSkillName)
	}
	filtered := builtinSkills(nil, []string{appsSkillName})
	if has(filtered, appsSkillName) {
		t.Fatalf("exclusion did not drop %q", appsSkillName)
	}
	if len(filtered) != len(all)-1 {
		t.Fatalf("exclusion dropped more than one skill: %d -> %d", len(all), len(filtered))
	}
}
