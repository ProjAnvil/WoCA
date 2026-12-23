package scv

import (
	"context"
	"strings"
	"testing"

	coretools "github.com/projanvil/langchain-golang/core/tools"

	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/engine/tools"
)

// invoke runs one tool through the coretools interface the engine uses.
func invoke(ctx context.Context, t coretools.Tool, in map[string]any) (string, error) {
	res, err := t.Invoke(ctx, in)
	if err != nil {
		return "", err
	}
	return res.Content, nil
}

// Given a graph store and a remote client, When tool declarations are
// built and combined with UseBuiltin, Then exactly 7 tools come back with
// the expected read/write categories, the merged set slots beside the
// builtins, each half alone yields its subset (5 store-only, 2
// client-only), and both halves nil is an error.
func TestToolsShapes(t *testing.T) {
	s, _ := newTestStore(t)
	f := &fakeServe{}
	f.setJob(Status{JobID: "j_abc123", State: StateDone})
	c := newTestClient(t, f)

	decls, err := Tools(s, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(decls) != 7 {
		t.Fatalf("decls = %d, want 7", len(decls))
	}
	wantCat := map[string]tools.Category{
		"scv_repos": tools.CatRead, "scv_search": tools.CatRead,
		"scv_node": tools.CatRead, "scv_cypher": tools.CatRead,
		"scv_impact": tools.CatRead, "scv_job": tools.CatRead,
		"scv_run": tools.CatWrite,
	}
	for _, d := range decls {
		cat, ok := wantCat[d.Tool.Name()]
		if !ok {
			t.Fatalf("unexpected tool %q", d.Tool.Name())
		}
		if d.Category != cat {
			t.Fatalf("tool %q category = %v, want %v", d.Tool.Name(), d.Category, cat)
		}
	}

	// The declarations are host tools: they slot straight into WithTools
	// beside the builtins (UseBuiltin is one catch-all decl).
	merged := append([]engine.ToolDecl{engine.UseBuiltin()}, decls...)
	if len(merged) != 8 {
		t.Fatalf("merged decls = %d", len(merged))
	}

	// Halves are optional; both nil is an error.
	storeOnly, err := Tools(s, nil)
	if err != nil || len(storeOnly) != 5 {
		t.Fatalf("store-only tools = %d %v", len(storeOnly), err)
	}
	clientOnly, err := Tools(nil, c)
	if err != nil || len(clientOnly) != 2 {
		t.Fatalf("client-only tools = %d %v", len(clientOnly), err)
	}
	if _, err := Tools(nil, nil); err == nil {
		t.Fatal("both nil accepted")
	}
}

// Given store tools bound to the demo snapshot, When scv_repos,
// scv_search, and scv_impact are invoked, Then each returns the expected
// rendering: the repo report, a search hit or "(no hits)", and impact JSON
// naming the helper with direction out.
func TestToolsInvokeGraphQueries(t *testing.T) {
	s, _ := newTestStore(t)
	decls, err := Tools(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]coretools.Tool{}
	for _, d := range decls {
		byName[d.Tool.Name()] = d.Tool
	}

	ctx := t.Context()
	res, err := invoke(ctx, byName["scv_repos"], map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if res != "demo: 4 nodes, 1 edges" {
		t.Fatalf("scv_repos = %q", res)
	}

	res, err = invoke(ctx, byName["scv_search"], map[string]any{"repo": "demo", "query": "helper"})
	if err != nil {
		t.Fatal(err)
	}
	if res != "demo:main.helper [Method] helper.go" {
		t.Fatalf("scv_search = %q", res)
	}

	res, err = invoke(ctx, byName["scv_search"], map[string]any{"repo": "demo", "query": "nosuchsymbol"})
	if err != nil {
		t.Fatal(err)
	}
	if res != "(no hits)" {
		t.Fatalf("scv_search no-hits = %q", res)
	}

	res, err = invoke(ctx, byName["scv_impact"], map[string]any{"repo": "demo", "key": "demo:main.main"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, `"demo:main.helper"`) || !strings.Contains(res, `"direction": "out"`) {
		t.Fatalf("scv_impact = %q", res)
	}
}
