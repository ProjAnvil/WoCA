package agentbuild

import (
	"testing"

	"github.com/projanvil/woca/internal/mcp"
)

func TestRefreshMCPTools(t *testing.T) {
	// A client whose server is gone yields no tools without panicking.
	client := mcp.NewStdio("gone", "sh", "-c", "exit 0")
	if got := refreshMCPTools(t.Context(), testLogger(), []*mcp.Client{client}); len(got) != 0 {
		t.Fatalf("refresh = %d tools", len(got))
	}
	if got := refreshMCPTools(t.Context(), testLogger(), nil); len(got) != 0 {
		t.Fatalf("nil clients = %d tools", len(got))
	}
}
