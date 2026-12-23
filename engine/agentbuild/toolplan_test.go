package agentbuild

import (
	"context"
	"testing"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

func hostProbe(name string) coretools.Tool {
	return tools.MustTool(coretools.FromFunc(name, "probe",
		func(ctx context.Context, args map[string]any) (any, error) { return "ok", nil }))
}

// Given plans of every shape (nil, named selection plus host tools, a
// layer with omissions, empty, and a verbatim registry), When
// buildRegistry builds, Then nil means the full default layer, host
// tools keep their declared categories, omit removes by name, an empty
// plan is host-only, and a provided registry passes through verbatim.
func TestBuildRegistryPlan(t *testing.T) {
	dir := t.TempDir()

	t.Run("nil plan is the full default layer", func(t *testing.T) {
		reg, err := buildRegistry(dir, nil, nil, nil)
		if err != nil {
			t.Fatalf("buildRegistry: %v", err)
		}
		if got := len(reg.All()); got != len(tools.BuiltinNames()) {
			t.Errorf("got %d tools, want %d", got, len(tools.BuiltinNames()))
		}
	})

	t.Run("select names plus host tools", func(t *testing.T) {
		plan := &ToolPlan{
			RegistryNames: []string{"Read", "Grep"},
			HostTools:     []HostTool{{Tool: hostProbe("kb_search"), Category: tools.CatRead}},
		}
		reg, err := buildRegistry(dir, nil, plan, nil)
		if err != nil {
			t.Fatalf("buildRegistry: %v", err)
		}
		if got := len(reg.All()); got != 3 {
			t.Fatalf("got %d tools, want 3 (Read, Grep, kb_search)", got)
		}
		if cat := reg.CategoryOf("kb_search"); cat != tools.CatRead {
			t.Errorf("declared category lost: %v", cat)
		}
	})

	t.Run("whole layer minus omit", func(t *testing.T) {
		plan := &ToolPlan{All: true, Omit: []string{"Bash", "Write"}}
		reg, err := buildRegistry(dir, nil, plan, nil)
		if err != nil {
			t.Fatalf("buildRegistry: %v", err)
		}
		if _, ok := reg.Get("Bash"); ok {
			t.Error("Bash survived the omission")
		}
		if _, ok := reg.Get("Read"); !ok {
			t.Error("Read must survive")
		}
		if got := len(reg.All()); got != len(tools.BuiltinNames())-2 {
			t.Errorf("got %d tools, want %d", got, len(tools.BuiltinNames())-2)
		}
	})

	t.Run("empty selection is the host-only registry", func(t *testing.T) {
		plan := &ToolPlan{}
		reg, err := buildRegistry(dir, nil, plan, nil)
		if err != nil {
			t.Fatalf("buildRegistry: %v", err)
		}
		if got := reg.All(); len(got) != 0 {
			t.Fatalf("want an empty registry, got %d tools", len(got))
		}
	})

	t.Run("verbatim registry short-circuits", func(t *testing.T) {
		mine := tools.NewEmptyRegistry(dir, nil)
		mine.RegisterCategorized(hostProbe("only_mine"), tools.CatMeta)
		reg, err := buildRegistry(dir, nil, &ToolPlan{All: true}, mine)
		if err != nil {
			t.Fatalf("buildRegistry: %v", err)
		}
		if reg != mine {
			t.Fatal("ToolRegistry must pass through verbatim")
		}
	})
}

// Given extra tools and an omit list (or a nil plan), When omitExtra
// filters, Then omitted names are dropped and a nil plan passes extras
// through untouched.
func TestOmitExtra(t *testing.T) {
	extra := []coretools.Tool{hostProbe("mcp_one"), hostProbe("mcp_two")}
	plan := &ToolPlan{Omit: []string{"mcp_one"}}
	got := omitExtra(extra, plan)
	if len(got) != 1 || got[0].Name() != "mcp_two" {
		t.Fatalf("omitExtra = %v", got)
	}
	if omitExtra(extra, nil) == nil || len(omitExtra(extra, nil)) != 2 {
		t.Fatal("nil plan must pass extras through untouched")
	}
}

// Given host rules and loaded rules, When mergeRules combines them,
// Then host rules lead the allow list with deny/ask merged, and empty
// host rules keep the loaded ordering.
func TestMergeRules(t *testing.T) {
	host := permissions.Rules{Allow: []string{"corpit_*"}, Deny: []string{"Bash(rm *)"}}
	loaded := permissions.Rules{Allow: []string{"Read"}, Ask: []string{"Write"}}
	merged := mergeRules(host, &loaded)
	if merged.Allow[0] != "corpit_*" || merged.Allow[1] != "Read" {
		t.Errorf("host rules must lead the allow list: %v", merged.Allow)
	}
	if len(merged.Deny) != 1 || merged.Ask[0] != "Write" {
		t.Errorf("deny/ask merge wrong: %v / %v", merged.Deny, merged.Ask)
	}
	// Empty host rules keep the loaded pointer semantics.
	if got := mergeRules(permissions.Rules{}, &loaded); got.Allow[0] != "Read" {
		t.Errorf("empty host rules must not reorder: %v", got.Allow)
	}
}
