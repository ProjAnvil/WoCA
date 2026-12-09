package agentbuild

import (
	"slices"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/platform/executor"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// ToolPlan is the compiled tool composition (engine ToolDecl list, spec
// §1): which builtin layer the registry starts from, the host tool
// entries with their declared categories, and post-assembly exclusions.
// A nil ToolPlan is the CLI posture — the full default layer, no host
// entries, no exclusions.
type ToolPlan struct {
	// All selects the whole default layer (UseBuiltin). With All, Omit
	// subtracts; RegistryNames is ignored.
	// Without All, RegistryNames is the exact builtin set (empty = none —
	// the host-only registry).
	All           bool
	RegistryNames []string
	HostTools     []HostTool
	// Omit subtracts from the FINAL assembled set — registry builtins,
	// host tools, and the integration layer (MCP, plugins, extras) alike.
	Omit []string
}

// HostTool is one host tool entry with its declared permission category
// (the category the permission mode arms see).
type HostTool struct {
	Tool     coretools.Tool
	Category tools.Category
}

// buildRegistry materializes the plan's registry: the selected builtin
// layer with host tools registered under their declared categories.
// toolRegistry (the host's verbatim registry, engine Options.ToolRegistry)
// short-circuits the whole construction.
func buildRegistry(workdir string, x executor.Executor, plan *ToolPlan, toolRegistry *tools.Registry) (*tools.Registry, error) {
	if toolRegistry != nil {
		return toolRegistry, nil
	}
	if plan == nil {
		return tools.NewRegistryWithExecutor(workdir, x), nil
	}
	if !plan.All && len(plan.RegistryNames) == 0 {
		reg := tools.NewEmptyRegistry(workdir, x)
		registerHostTools(reg, plan.HostTools)
		return reg, nil
	}
	var reg *tools.Registry
	if plan.All {
		names := tools.BuiltinNames()
		if len(plan.Omit) > 0 {
			names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(plan.Omit, n) })
		}
		r, err := tools.NewRegistryWithBuiltins(workdir, x, names...)
		if err != nil {
			return nil, err
		}
		reg = r
	} else {
		r, err := tools.NewRegistryWithBuiltins(workdir, x, plan.RegistryNames...)
		if err != nil {
			return nil, err
		}
		reg = r
	}
	registerHostTools(reg, plan.HostTools)
	return reg, nil
}

func registerHostTools(reg *tools.Registry, host []HostTool) {
	for _, h := range host {
		reg.RegisterCategorized(h.Tool, h.Category)
	}
}

// omitExtra filters the integration layer (MCP, plugin, extra tools)
// against the plan's exclusions.
func omitExtra(extra []coretools.Tool, plan *ToolPlan) []coretools.Tool {
	if plan == nil || len(plan.Omit) == 0 {
		return extra
	}
	return slices.DeleteFunc(extra, func(t coretools.Tool) bool {
		return slices.Contains(plan.Omit, t.Name())
	})
}

// toolFilterFor compiles the plan (or a verbatim registry) into the
// agent's ToolFilter: nil for the CLI posture; a verbatim registry allows
// exactly its own tools plus the integration layer; under a whole-layer
// reference only the exclusions drop; under an explicit selection the
// allowed set is the selected builtins, the host tools, and the
// integration layer (MCP/plugin/extra tools stay governed by their own
// options).
func toolFilterFor(toolRegistry *tools.Registry, plan *ToolPlan, extra []coretools.Tool) func(name string) bool {
	if toolRegistry != nil {
		allow := make(map[string]bool, toolRegistry.Count()+len(extra))
		for _, t := range toolRegistry.All() {
			allow[t.Name()] = true
		}
		for _, t := range extra {
			allow[t.Name()] = true
		}
		return func(name string) bool { return allow[name] }
	}
	if plan == nil {
		return nil
	}
	if plan.All {
		if len(plan.Omit) == 0 {
			return nil
		}
		return func(name string) bool { return !slices.Contains(plan.Omit, name) }
	}
	allow := make(map[string]bool, len(plan.RegistryNames)+len(plan.HostTools)+len(extra))
	for _, n := range plan.RegistryNames {
		allow[n] = true
	}
	for _, h := range plan.HostTools {
		allow[h.Tool.Name()] = true
	}
	for _, t := range extra {
		allow[t.Name()] = true
	}
	return func(name string) bool { return allow[name] }
}

// applyOmitToRegistry removes the plan's exclusions from the assembled
// registry (builtins and host tools alike).
func applyOmitToRegistry(reg *tools.Registry, plan *ToolPlan) {
	if plan == nil {
		return
	}
	for _, name := range plan.Omit {
		reg.Unregister(name)
	}
}

// mergeRules places the host's rules ahead of the settings-loaded rules:
// within a list, the host entry wins first-match; across lists, the
// global deny > ask > allow precedence already orders host vs settings.
// A nil settings loader keeps the host rules alone.
func mergeRules(host permissions.Rules, settings *permissions.Rules) *permissions.Rules {
	loaded := permissions.Rules{}
	if settings != nil {
		loaded = *settings
	}
	if len(host.Allow) == 0 && len(host.Deny) == 0 && len(host.Ask) == 0 {
		return &loaded
	}
	merged := permissions.Rules{
		Allow: append(slices.Clone(host.Allow), loaded.Allow...),
		Deny:  append(slices.Clone(host.Deny), loaded.Deny...),
		Ask:   append(slices.Clone(host.Ask), loaded.Ask...),
	}
	return &merged
}
