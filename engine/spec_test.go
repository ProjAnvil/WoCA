package engine

import (
	"context"
	"errors"
	"testing"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/tools"
)

func probeTool(name string) coretools.Tool {
	return tools.MustTool(coretools.FromFunc(name, "probe",
		func(ctx context.Context, args map[string]any) (any, error) { return "ok", nil }))
}

// TestToolPlanFor: Given the tool-declaration shapes (nil list, layer
// reference, selections with host tools, Skill, trims, empty list) and the
// invalid ones, When toolPlanFor compiles each, Then nil keeps the CLI
// posture, NoBuiltinTools forces the empty plan and rejects UseBuiltin,
// selections split into registry/agent/host entries, trim-only agent tools
// reject by name, and every malformed decl errors with
// ErrInvalidToolDecl.
func TestToolPlanFor(t *testing.T) {
	host := HostTool(probeTool("kb_search"), tools.CatRead)

	t.Run("nil list is the CLI posture", func(t *testing.T) {
		plan, err := toolPlanFor(false, nil)
		if plan != nil || err != nil {
			t.Fatalf("nil Tools must compile to a nil plan, got %v, %v", plan, err)
		}
	})

	t.Run("NoBuiltinTools forces the empty selection", func(t *testing.T) {
		plan, err := toolPlanFor(true, nil)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if plan == nil || plan.All || len(plan.RegistryNames) != 0 || len(plan.HostTools) != 0 {
			t.Fatalf("NoBuiltinTools + nil list must compile to the empty plan: %+v", plan)
		}
	})

	t.Run("NoBuiltinTools rejects the layer reference", func(t *testing.T) {
		if _, err := toolPlanFor(true, []ToolDecl{UseBuiltin()}); !errors.Is(err, ErrInvalidToolDecl) {
			t.Fatalf("UseBuiltin under NoBuiltinTools = %v, want ErrInvalidToolDecl", err)
		}
	})

	t.Run("select plus host", func(t *testing.T) {
		plan, err := toolPlanFor(false, append(Use("Read", "Glob"), host))
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if plan.All {
			t.Error("select list must not set All")
		}
		if got := plan.RegistryNames; len(got) != 2 || got[0] != "Read" || got[1] != "Glob" {
			t.Errorf("RegistryNames = %v", got)
		}
		if len(plan.HostTools) != 1 || plan.HostTools[0].Category != tools.CatRead {
			t.Errorf("HostTools = %+v", plan.HostTools)
		}
	})

	// Issue #3: Skill — the one agent-built tool name-selectable in Use
	// (the skills subsystem's entry point). It routes to AgentTools, not
	// RegistryNames: the registry does not own it; the agent appends it
	// only when skills load.
	t.Run("Skill routes to AgentTools", func(t *testing.T) {
		plan, err := toolPlanFor(false, append(Use("Read", "Skill"), host))
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if got := plan.RegistryNames; len(got) != 1 || got[0] != "Read" {
			t.Errorf("RegistryNames = %v, want only Read", got)
		}
		if got := plan.AgentTools; len(got) != 1 || got[0] != "Skill" {
			t.Errorf("AgentTools = %v, want [Skill]", got)
		}
	})

	// The other agent-built families stay trim-only (UseBuiltin's Omit):
	// selecting Task by name is a declaration error, not a silent no-op.
	t.Run("trim-only agent tools are rejected by name", func(t *testing.T) {
		if _, err := toolPlanFor(false, Use("Task")); !errors.Is(err, ErrInvalidToolDecl) {
			t.Fatalf("Use(\"Task\") = %v, want ErrInvalidToolDecl", err)
		}
	})

	t.Run("whole layer minus exceptions", func(t *testing.T) {
		plan, err := toolPlanFor(false, []ToolDecl{UseBuiltin("Bash", "WebFetch"), host})
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if !plan.All || len(plan.Omit) != 2 || plan.Omit[0] != "Bash" || plan.Omit[1] != "WebFetch" {
			t.Fatalf("All/Omit = %v/%v", plan.All, plan.Omit)
		}
	})

	t.Run("empty non-nil list is the host-only registry", func(t *testing.T) {
		plan, err := toolPlanFor(false, []ToolDecl{})
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if plan.All || len(plan.RegistryNames) != 0 || len(plan.HostTools) != 0 {
			t.Errorf("empty list must compile to an empty selection: %+v", plan)
		}
	})

	t.Run("rejections", func(t *testing.T) {
		cases := []struct {
			name string
			decl []ToolDecl
		}{
			{"hand-written star", []ToolDecl{{BuiltinName: "*"}}},
			{"two layer refs", []ToolDecl{UseBuiltin(), UseBuiltin("Read")}},
			{"unknown builtin", []ToolDecl{{BuiltinName: "Teleport"}}},
			{"trim-only agent tool", Use("Task")},
			{"bare host tool no marker", []ToolDecl{{Tool: probeTool("x"), Category: tools.CatRead}}},
			{"builtin and tool both set", []ToolDecl{{BuiltinName: "Read", Tool: probeTool("x")}}},
			{"empty decl", []ToolDecl{{}}},
		}
		for _, tc := range cases {
			if _, err := toolPlanFor(false, tc.decl); !errors.Is(err, ErrInvalidToolDecl) {
				t.Errorf("%s: want ErrInvalidToolDecl, got %v", tc.name, err)
			}
		}
	})
}

// TestBuildOptionsCarriesToolPlan: Given a valid tool selection and an
// invalid one, When buildOptions bridges them, Then the compiled plan
// survives the bridge and an invalid decl fails the build.
func TestBuildOptionsCarriesToolPlan(t *testing.T) {
	o := Options{Model: DefaultAnthropic, Tools: append(Use("Read", "Grep"), HostTool(probeTool("kb_search"), tools.CatRead))}
	bo, err := o.buildOptions("go")
	if err != nil {
		t.Fatalf("buildOptions: %v", err)
	}
	if bo.ToolPlan == nil || len(bo.ToolPlan.RegistryNames) != 2 || len(bo.ToolPlan.HostTools) != 1 {
		t.Fatalf("ToolPlan did not survive the bridge: %+v", bo.ToolPlan)
	}

	bad := Options{Model: DefaultAnthropic, Tools: []ToolDecl{{BuiltinName: "Teleport"}}}
	if _, err := bad.buildOptions("go"); !errors.Is(err, ErrInvalidToolDecl) {
		t.Fatalf("invalid plan must fail the build, got %v", err)
	}
}
