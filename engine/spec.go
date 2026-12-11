// Tool composition (spec 2026-12-09 §1-§2): the flat ToolDecl list hosts
// mix builtin references and host tools in. The registry-side mechanics
// live in tools (NewRegistryWithBuiltins, RegisterCategorized); this file
// is the public composition vocabulary and its compilation into the
// agentbuild ToolPlan.

package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
)

// ToolDecl is one entry of the assembled tool list. Exactly one of the
// three forms is valid (toolPlanFor validates and returns
// ErrInvalidToolDecl otherwise); list order is assembly order:
//   - a whole-layer reference: only via UseBuiltin (BuiltinName "*"; hosts
//     do not hand-write this form)
//   - a named builtin or agent tool: BuiltinName set — a registry
//     default-layer name, or "Skill" (the skills subsystem's agent-built
//     entry point, present only when skills load — the name a host
//     selects to compose a skills-driven session: Use("Read", "Skill"));
//     the Task family and goal/cron tools are addressable through the
//     Omit list of UseBuiltin instead (trim-only)
//   - a host tool: Tool set, Category required (the permission mode arms
//     see the declared class, not the unknown-name fail-closed CatShell)
type ToolDecl struct {
	BuiltinName string
	Omit        []string       // only with "*": the default layer minus these names
	Tool        coretools.Tool // host tool implementing the tool interface
	Category    tools.Category // required with Tool; ignored otherwise

	// layer marks the "*" whole-layer reference and host marks a
	// categorized host tool — both are constructible only through
	// UseBuiltin/HostTool, so a hand-written decl cannot smuggle a
	// category it never declared (CatRead is the zero value; without the
	// marker, ToolDecl{Tool: t} would silently pass as read-only).
	layer bool
	host  bool
}

// builtinAll marks the whole-default-layer reference (UseBuiltin's form).
const builtinAll = "*"

// selectableAgentTools are the agent-built tools addressable by name in
// Use (spec §1's select knob). Today that is Skill alone — the skills
// subsystem's entry point and the one agent-built tool a host composing a
// skills-driven session must be able to keep (issue #3). The remaining
// agent-built families (Task, cron, teams, memory) stay trim-only via
// UseBuiltin's Omit list.
var selectableAgentTools = []string{agentbuild.SkillToolName}

// UseBuiltin returns the whole default tool layer as one list entry, minus
// the named exceptions — the trim knob. The exceptions also subtract from
// the integration layer (MCP, plugin, extra tools).
func UseBuiltin(except ...string) ToolDecl {
	return ToolDecl{BuiltinName: builtinAll, Omit: slices.Clone(except), layer: true}
}

// Use expands builtin names into list entries — the select knob (exactly
// these tools, nothing else unless paired with host tools). Besides the
// registry builtins, the agent-built Skill tool is name-selectable
// (issue #3): Use("Read", "Skill") composes the skills-driven session —
// manifest in the system prompt, body via the Skill tool, references via
// Read. Selecting Skill without loading skills binds an unadvertised,
// inert tool (no manifest; a call errors "unknown skill").
func Use(names ...string) []ToolDecl {
	out := make([]ToolDecl, 0, len(names))
	for _, n := range names {
		out = append(out, ToolDecl{BuiltinName: n})
	}
	return out
}

// HostTool wraps a host tool with its declared permission category.
func HostTool(t coretools.Tool, cat tools.Category) ToolDecl {
	return ToolDecl{Tool: t, Category: cat, host: true}
}

// ErrInvalidToolDecl rejects malformed declarations: empty entries,
// BuiltinName/Tool XOR violations, "*" written by hand, and host tools
// without a category.
var ErrInvalidToolDecl = errors.New("engine: invalid tool declaration")

// toolPlanFor compiles the Tools list into the agentbuild ToolPlan. A nil
// list without NoBuiltinTools is the CLI posture (nil plan); NoBuiltinTools
// forces a non-nil plan so a nil or empty list stays the empty host-only
// registry instead of restoring the builtin set. Validation: one
// whole-layer reference at most (none at all under NoBuiltinTools), named
// builtins checked against the registry's default layer, agent tool names
// (Skill) routed to AgentTools, host tools only via HostTool (the host
// marker carries the declared category — hand-written Tool+Category pairs
// are rejected).
func toolPlanFor(noBuiltin bool, decls []ToolDecl) (*agentbuild.ToolPlan, error) {
	if decls == nil && !noBuiltin {
		return nil, nil
	}
	plan := &agentbuild.ToolPlan{}
	for _, d := range decls {
		switch {
		case d.BuiltinName == builtinAll:
			if !d.layer {
				return nil, fmt.Errorf("%w: whole-layer reference only via UseBuiltin", ErrInvalidToolDecl)
			}
			if noBuiltin {
				return nil, fmt.Errorf("%w: NoBuiltinTools excludes the builtin layer (UseBuiltin)", ErrInvalidToolDecl)
			}
			if plan.All || len(plan.RegistryNames) > 0 {
				return nil, fmt.Errorf("%w: at most one builtin-layer reference per list", ErrInvalidToolDecl)
			}
			plan.All = true
			plan.Omit = append(plan.Omit, d.Omit...)
		case d.BuiltinName != "":
			if d.Tool != nil {
				return nil, fmt.Errorf("%w: %q sets both BuiltinName and Tool", ErrInvalidToolDecl, d.BuiltinName)
			}
			if slices.Contains(selectableAgentTools, d.BuiltinName) {
				plan.AgentTools = append(plan.AgentTools, d.BuiltinName)
				continue
			}
			if !slices.Contains(tools.BuiltinNames(), d.BuiltinName) {
				return nil, fmt.Errorf("%w: unknown builtin %q (valid: registry defaults, agent tools (%s), + UseBuiltin)",
					ErrInvalidToolDecl, d.BuiltinName, strings.Join(selectableAgentTools, ", "))
			}
			plan.RegistryNames = append(plan.RegistryNames, d.BuiltinName)
		case d.Tool != nil:
			if !d.host {
				return nil, fmt.Errorf("%w: host tool %q must come via HostTool (declared category)", ErrInvalidToolDecl, d.Tool.Name())
			}
			plan.HostTools = append(plan.HostTools, agentbuild.HostTool{Tool: d.Tool, Category: d.Category})
		default:
			return nil, fmt.Errorf("%w: empty declaration", ErrInvalidToolDecl)
		}
	}
	return plan, nil
}

// AgentSpec is the declarative agent syntax (spec 2026-12-09 §2): the
// same grouped structs Options embeds — one definition, two syntaxes.
// Compile translates a spec into functional options; hosts mix a spec
// with spot options freely (engine.New(ctx, append(spec.Compile(),
// WithMaxTurns(9))...)).
type AgentSpec struct {
	Name   string // labels telemetry, approval cards, logs
	Model  ModelSpec
	Prompt SystemPrompt // nil = DefaultPrompt (CLI posture)

	Tools        []ToolDecl      // nil = UseBuiltin (CLI posture)
	ToolRegistry *tools.Registry // full ownership; Tools ignored
	// NoBuiltinTools forces the empty host-only registry when Tools is
	// nil or empty (WithoutBuiltinTools).
	NoBuiltinTools bool

	Permission PermissionSpec
	Limits     LimitsSpec
	Interrupts InterruptSpec
	Memory     MemorySpec
	Storage    StorageSpec
	Logging    LogSpec

	// Generation params (per model call).
	MaxTokens      int
	ThinkingBudget int
	Temperature    float64

	Workdir              string
	CheckpointDir        string
	Sandbox              string
	SandboxAPIKey        string
	MCPServers           []string
	AutoCompactThreshold int
	AutoCompactDisabled  bool
	Settings             settings.Source
	Plugins              []Plugin
	Telemetry            []TelemetrySink
}

// Compile translates the spec into functional options — the one-way
// bridge. The Options the spec produces are exactly the Options a host
// would set field by field.
func (s AgentSpec) Compile() []Option {
	return []Option{
		func(o *Options) { o.Model = s.Model },
		func(o *Options) { o.Prompt = s.Prompt },
		func(o *Options) { o.Tools = s.Tools },
		func(o *Options) { o.NoBuiltinTools = s.NoBuiltinTools },
		func(o *Options) { o.ToolRegistry = s.ToolRegistry },
		func(o *Options) { o.Permission = s.Permission },
		func(o *Options) { o.Limits = s.Limits },
		func(o *Options) { o.Interrupts = s.Interrupts },
		func(o *Options) { o.Memory = s.Memory },
		func(o *Options) { o.Storage = s.Storage },
		func(o *Options) { o.Logging = s.Logging },
		func(o *Options) {
			o.MaxTokens, o.ThinkingBudget, o.Temperature = s.MaxTokens, s.ThinkingBudget, s.Temperature
		},
		func(o *Options) { o.Workdir = s.Workdir },
		func(o *Options) { o.CheckpointDir = s.CheckpointDir },
		func(o *Options) { o.Sandbox, o.SandboxAPIKey = s.Sandbox, s.SandboxAPIKey },
		func(o *Options) { o.MCPServers = s.MCPServers },
		func(o *Options) {
			o.AutoCompactThreshold, o.AutoCompactDisabled = s.AutoCompactThreshold, s.AutoCompactDisabled
		},
		func(o *Options) { o.Settings = s.Settings },
		func(o *Options) { o.Plugins = s.Plugins },
		func(o *Options) { o.Telemetry = s.Telemetry },
	}
}
