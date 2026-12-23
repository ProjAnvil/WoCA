package a2a

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoGRPCImports guards the JSON-RPC-only boundary of this package: the
// gRPC runtime costs ~9 MB of linked binary for a binding only the grpc
// sibling package serves. Hosts opt into gRPC by importing
// partners/net/a2a/grpc — this package stays grpc-free.
func TestNoGRPCImports(t *testing.T) {
	banned := []string{
		"github.com/a2aproject/a2a-go/v2/a2agrpc",
		"github.com/a2aproject/a2a-go/v2/a2apb",
		"github.com/a2aproject/a2a-go/v2/a2acompat",
		"google.golang.org/grpc",
		"google.golang.org/protobuf",
	}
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
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, b := range banned {
				if path == b || strings.HasPrefix(path, b+"/") {
					t.Errorf("%s imports banned package %q (JSON-RPC-only boundary; gRPC lives in the grpc sibling)", name, path)
				}
			}
		}
	}
}
