package tools

import (
	"context"
	"strings"
	"testing"

	coretools "github.com/projanvil/langchain-golang/core/tools"
)

// Given the BuiltinNames list,
// When it is checked against a default registry,
// Then it holds exactly 18 names and every one is registered.
func TestBuiltinNamesStable(t *testing.T) {
	names := BuiltinNames()
	if len(names) != 18 {
		t.Fatalf("BuiltinNames: got %d names, want 18: %v", len(names), names)
	}
	// The list must match the factories exactly — a name that cannot be
	// built would strand NewRegistryWithBuiltins callers.
	reg := NewRegistry(t.TempDir())
	for _, n := range names {
		if _, ok := reg.Get(n); !ok {
			t.Errorf("BuiltinNames lists %q but the registry does not register it", n)
		}
	}
}

// Given NewEmptyRegistry,
// When its tools and shared plumbing are inspected,
// Then no tools are registered but the todo store and background shells
// exist.
func TestNewEmptyRegistry(t *testing.T) {
	r := NewEmptyRegistry(t.TempDir(), nil)
	if got := r.All(); len(got) != 0 {
		t.Fatalf("NewEmptyRegistry registered %d tools, want 0: %v", len(got), got)
	}
	// Plumbing is live: the todo store and background shells exist.
	if r.TodoStore() == nil || r.Background() == nil {
		t.Fatal("NewEmptyRegistry lost the shared plumbing (todos/background)")
	}
}

// Given three builtin names in non-default order,
// When NewRegistryWithBuiltins builds the registry,
// Then exactly those tools register in the default layer's order.
func TestNewRegistryWithBuiltins(t *testing.T) {
	r, err := NewRegistryWithBuiltins(t.TempDir(), nil, "Read", "Grep", "Glob")
	if err != nil {
		t.Fatalf("NewRegistryWithBuiltins: %v", err)
	}
	got := r.All()
	if len(got) != 3 {
		t.Fatalf("got %d tools, want 3", len(got))
	}
	// Registration order is the default layer's, not the argument's.
	for i, want := range []string{"Read", "Glob", "Grep"} {
		if got[i].Name() != want {
			t.Errorf("tool[%d] = %q, want %q (default order contract)", i, got[i].Name(), want)
		}
	}
}

// Given an unknown builtin name among valid ones,
// When NewRegistryWithBuiltins builds,
// Then it errors listing the valid names.
func TestNewRegistryWithBuiltinsUnknownName(t *testing.T) {
	_, err := NewRegistryWithBuiltins(t.TempDir(), nil, "Read", "NotATool")
	if err == nil {
		t.Fatal("unknown builtin name must error")
	}
	if !strings.Contains(err.Error(), "Read") || !strings.Contains(err.Error(), "Bash") {
		t.Errorf("error should list valid names, got: %v", err)
	}
}

// hostProbeTool is a stand-in host tool exercising the declared-category
// path end to end.
func hostProbeTool(name string) coretools.Tool {
	return MustTool(coretools.FromFunc(name, "probe", func(ctx context.Context, args map[string]any) (any, error) {
		return "ok", nil
	}))
}

// Given a host tool registered with a declared category,
// When the package and registry category views are consulted and a builtin
// name is overridden,
// Then the declared category wins in the registry-aware view while unknown
// names fail closed to CatShell in the package view.
func TestRegisterCategorizedPrecedence(t *testing.T) {
	r := NewEmptyRegistry(t.TempDir(), nil)
	r.RegisterCategorized(hostProbeTool("kb_search"), CatRead)

	// Unknown-name fail-closed is the package default; the DECLARED
	// category wins in the registry-aware view.
	if got := CategoryOf("kb_search"); got != CatShell {
		t.Errorf("package CategoryOf (no registry): got %v, want CatShell (fail-closed)", got)
	}
	if got := r.CategoryOf("kb_search"); got != CatRead {
		t.Errorf("registry CategoryOf: got %v, want CatRead (declared)", got)
	}
	if !r.IsReadOnly("kb_search", nil) {
		t.Error("declared CatRead tool should be read-only")
	}

	// A declared category also overrides a static-table name.
	r.RegisterCategorized(hostProbeTool("Write"), CatMeta)
	if got := r.CategoryOf("Write"); got != CatMeta {
		t.Errorf("declared override of builtin name: got %v, want CatMeta", got)
	}
}

// Given registered tools including a categorized host tool,
// When each is unregistered,
// Then it disappears from the registry and its declared category falls
// back to fail-closed CatShell.
func TestUnregister(t *testing.T) {
	r, err := NewRegistryWithBuiltins(t.TempDir(), nil, "Read", "Grep")
	if err != nil {
		t.Fatalf("NewRegistryWithBuiltins: %v", err)
	}
	r.Unregister("Read")
	if _, ok := r.Get("Read"); ok {
		t.Error("Read still registered after Unregister")
	}
	if got := r.All(); len(got) != 1 || got[0].Name() != "Grep" {
		t.Fatalf("want [Grep] after unregistering Read, got %v", got)
	}
	// Removing a declared category too: kb_search falls back to fail-closed.
	r.RegisterCategorized(hostProbeTool("kb_search"), CatRead)
	r.Unregister("kb_search")
	if got := r.CategoryOf("kb_search"); got != CatShell {
		t.Errorf("category outlived its tool: got %v, want CatShell", got)
	}
}
