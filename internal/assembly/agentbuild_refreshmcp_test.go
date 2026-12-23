package assembly

import (
	"github.com/projanvil/woca/engine/agentbuild"

	"testing"

	"github.com/projanvil/woca/engine/mcp"
)

// Given a client whose server process exits immediately and a nil client
// list, RefreshMCPTools yields no tools without panicking.
func TestRefreshMCPTools(t *testing.T) {
	// A client whose server is gone yields no tools without panicking.
	client := mcp.NewStdio("gone", "sh", "-c", "exit 0")
	if got := agentbuild.RefreshMCPTools(t.Context(), testLogger(), []*mcp.Client{client}); len(got) != 0 {
		t.Fatalf("refresh = %d tools", len(got))
	}
	if got := agentbuild.RefreshMCPTools(t.Context(), testLogger(), nil); len(got) != 0 {
		t.Fatalf("nil clients = %d tools", len(got))
	}
}
