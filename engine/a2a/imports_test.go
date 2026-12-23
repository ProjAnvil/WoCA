package a2a

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStdlibOnly guards the layering contract: the semantics package is a
// stdlib-plus-engine-internal leaf (the machinetag position). Wire
// transports and the a2a-go SDK live in the partners battery
// (partners/net/a2a), so any third-party import here — the SDK itself
// included — breaks the split. With imports so constrained, SDK types
// cannot appear in exported signatures either; the import list is the
// guard.
func TestStdlibOnly(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			// Stdlib paths have no dot in the first segment ("iter",
			// "sync"); module paths do. Project-internal paths are the
			// only module paths allowed.
			first := path
			if i := strings.IndexByte(path, '/'); i >= 0 {
				first = path[:i]
			}
			if !strings.Contains(first, ".") {
				continue // stdlib
			}
			if !strings.HasPrefix(path, "github.com/projanvil/") {
				t.Errorf("%s imports third-party package %q (semantics must be stdlib+engine-internal; the SDK belongs to partners/net)", name, path)
			}
		}
	}
}
