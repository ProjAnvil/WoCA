package assembly

import (
	"slices"
	"testing"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/skills"
)

// Given the apps-enabled switch in either state, When BuildAgent assembles
// and a claude-env selection then live-reloads the skill layers, Then the
// interactive-apps authoring skill follows the build-time snapshot: present
// when the capability is on, withheld when off, and a reload never
// resurrects it (the tool the skill advertises is absent from the assembled
// toolset).
func TestSkillReloadWithholdsAppsSkillWhenDisabled(t *testing.T) {
	hasAppsSkill := func(ap *agentbuild.App) bool {
		return slices.ContainsFunc(ap.SkillList(), func(s skills.Skill) bool {
			return s.Name == "interactive-apps"
		})
	}

	t.Run("disabled: withheld through the live reload", func(t *testing.T) {
		isolateEnv(t)
		seedSettings(t,
			[2]string{"memory-engine", "none"},
			[2]string{"apps-enabled", "false"},
		)
		opts := baseOpts(t, fakeOpenAI(t, "ok"))
		ap, _, err := BuildAgent(t.Context(), opts, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer ap.Agent.Close()
		if hasAppsSkill(ap) {
			t.Fatal("authoring skill present despite apps-enabled=false")
		}
		// The claude-env toggle rewrites the skill selection and reloads
		// the layers — the withheld name must survive the reload.
		if err := ap.ApplyClaudeEnv(nil, nil); err != nil {
			t.Fatalf("claude-env reload failed: %v", err)
		}
		if hasAppsSkill(ap) {
			t.Fatal("live reload resurrected the withheld authoring skill")
		}
	})

	t.Run("enabled: present through the live reload", func(t *testing.T) {
		isolateEnv(t)
		seedSettings(t, [2]string{"memory-engine", "none"})
		opts := baseOpts(t, fakeOpenAI(t, "ok"))
		ap, _, err := BuildAgent(t.Context(), opts, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer ap.Agent.Close()
		if !hasAppsSkill(ap) {
			t.Fatal("authoring skill missing at the default posture")
		}
		if err := ap.ApplyClaudeEnv(nil, nil); err != nil {
			t.Fatalf("claude-env reload failed: %v", err)
		}
		if !hasAppsSkill(ap) {
			t.Fatal("live reload dropped the authoring skill")
		}
	})
}
