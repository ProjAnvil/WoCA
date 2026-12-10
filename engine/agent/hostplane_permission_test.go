package agent

import (
	"context"
	"testing"

	"github.com/projanvil/langchain-golang/core/messages"
	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine/config"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/tools"
)

// hostPlaneAgent builds a bare agent wired with a registry carrying
// declared-category host tools — the evalPermission matrix fixture.
func hostPlaneAgent(t *testing.T, mode config.PermissionMode, regs ...func(*tools.Registry)) *Agent {
	t.Helper()
	reg := tools.NewEmptyRegistry(t.TempDir(), nil)
	for _, f := range regs {
		f(reg)
	}
	a := &Agent{mode: mode}
	a.registry = reg
	return a
}

// hostPlaneTool builds a host tool with a declared category.
func hostPlaneTool(name string, cat tools.Category) func(*tools.Registry) {
	return func(reg *tools.Registry) {
		t := tools.MustTool(coretools.FromFunc(name, "host plane fixture",
			func(ctx context.Context, args map[string]any) (any, error) {
				return "host-ok", nil
			}))
		reg.RegisterCategorized(t, cat)
	}
}

// plainHostTool registers a host tool with NO declared category — the
// fail-closed path (unknown name → CatShell).
func plainHostTool(name string) func(*tools.Registry) {
	return func(reg *tools.Registry) {
		reg.Register(tools.MustTool(coretools.FromFunc(name, "host plane fixture",
			func(ctx context.Context, args map[string]any) (any, error) {
				return "host-ok", nil
			})))
	}
}

func TestHostPlanePermissionMatrix(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		mode      config.PermissionMode
		declared  tools.Category
		plain     bool // true = registered WITHOUT a category (fail-closed)
		rules     *permissions.Rules
		tool      string
		wantAllow bool
		wantAsk   bool
	}{
		// Declared read-only host tool (kbcli's kb_search): passes default
		// and readOnly without a prompt — the declared class is the whole
		// mechanism.
		{name: "CatRead default", mode: config.ModeDefault, declared: tools.CatRead, tool: "kb_search", wantAllow: true},
		{name: "CatRead readOnly", mode: config.ModeReadOnly, declared: tools.CatRead, tool: "kb_search", wantAllow: true},
		{name: "CatRead plan", mode: config.ModeDefault, declared: tools.CatRead, tool: "kb_search", wantAllow: true},

		// Undeclared host tool: fail-closed CatShell — readOnly denies,
		// default asks.
		{name: "undeclared default asks", mode: config.ModeDefault, plain: true, tool: "mystery", wantAsk: true},
		{name: "undeclared readOnly denies", mode: config.ModeReadOnly, plain: true, tool: "mystery"},

		// Declared write host tool: readOnly denies, acceptEdits allows,
		// default asks.
		{name: "CatWrite readOnly denies", mode: config.ModeReadOnly, declared: tools.CatWrite, tool: "fs_put", wantAsk: false},
		{name: "CatWrite acceptEdits allows", mode: config.ModeAcceptEdits, declared: tools.CatWrite, tool: "fs_put", wantAllow: true},
		{name: "CatWrite default asks", mode: config.ModeDefault, declared: tools.CatWrite, tool: "fs_put", wantAsk: true},

		// Host allow rule (Sentia's RBAC'd write tools): resolves without a
		// prompt even in readOnly — the host declared trust ahead of the
		// mode arms.
		{name: "host allow rule beats readOnly", mode: config.ModeReadOnly, declared: tools.CatWrite, tool: "corpit_put",
			rules: &permissions.Rules{Allow: []string{"corpit_put"}}, wantAllow: true},

		// Host deny rule beats everything — the host can tighten.
		{name: "host deny beats own allow", mode: config.ModeDefault, declared: tools.CatRead, tool: "kb_search",
			rules: &permissions.Rules{Allow: []string{"kb_search"}, Deny: []string{"kb_search"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var regs []func(*tools.Registry)
			if tc.plain {
				regs = append(regs, plainHostTool(tc.tool))
			} else {
				regs = append(regs, hostPlaneTool(tc.tool, tc.declared))
			}
			a := hostPlaneAgent(t, tc.mode, regs...)
			a.perms = tc.rules
			call := messages.ToolCall{ID: "1", Name: tc.tool, Args: map[string]any{}}
			allow, ask := a.evalPermission(ctx, call)
			if allow != tc.wantAllow || ask != tc.wantAsk {
				t.Fatalf("evalPermission(%s, %s) = allow=%v ask=%v, want allow=%v ask=%v",
					tc.mode, tc.tool, allow, ask, tc.wantAllow, tc.wantAsk)
			}
		})
	}
}

// Declared categories must drive the speculative gate too: a CatRead host
// tool speculates; a CatWrite one waits for the tools node.
func TestHostPlaneDeclaredCategorySpeculation(t *testing.T) {
	ctx := context.Background()
	rd := hostPlaneAgent(t, config.ModeDefault, hostPlaneTool("kb_search", tools.CatRead))
	if !rd.speculativeAllowed(ctx, messages.ToolCall{ID: "1", Name: "kb_search", Args: map[string]any{}}) {
		t.Error("declared CatRead host tool should be speculation-eligible")
	}
	wr := hostPlaneAgent(t, config.ModeDefault, hostPlaneTool("fs_put", tools.CatWrite))
	if wr.speculativeAllowed(ctx, messages.ToolCall{ID: "2", Name: "fs_put", Args: map[string]any{}}) {
		t.Error("declared CatWrite host tool must not speculate")
	}
	// Undeclared stays out (CatShell is not read-only).
	un := hostPlaneAgent(t, config.ModeDefault)
	if un.speculativeAllowed(ctx, messages.ToolCall{ID: "3", Name: "mystery", Args: map[string]any{}}) {
		t.Error("undeclared host tool must not speculate (fail-closed)")
	}
}

// The nil-registry fallback keeps the package functions: a bare agent
// (tests, subagent paths without a registry) must evaluate exactly like
// before the registry-aware lookup existed.
func TestNilRegistryFallsBackToPackageTables(t *testing.T) {
	a := &Agent{mode: config.ModeReadOnly}
	call := messages.ToolCall{ID: "1", Name: "Read", Args: map[string]any{}}
	if allow, ask := a.evalPermission(context.Background(), call); !allow || ask {
		t.Fatalf("Read under readOnly (no registry) = %v/%v, want allowed", allow, ask)
	}
	// Read-only shell commands pass readOnly (IsReadOnlyCommand("ls") is
	// true — pre-existing semantics); a mutating one must not.
	ro := messages.ToolCall{ID: "2", Name: "Bash", Args: map[string]any{"command": "ls"}}
	if allow, ask := a.evalPermission(context.Background(), ro); !allow || ask {
		t.Fatalf("read-only Bash under readOnly (no registry) = %v/%v, want allowed", allow, ask)
	}
	mut := messages.ToolCall{ID: "3", Name: "Bash", Args: map[string]any{"command": "touch x.txt"}}
	if allow, _ := a.evalPermission(context.Background(), mut); allow {
		t.Fatal("mutating Bash under readOnly (no registry) must not be allowed")
	}
}
