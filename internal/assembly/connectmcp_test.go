package assembly

import (
	"testing"

	"github.com/projanvil/woca/engine/agentbuild"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// Given malformed specs, a stdio server that exits immediately, and an
// unreachable HTTP endpoint, ConnectMCP skips or fails each without
// returning any tools or clients.
func TestConnectMCP(t *testing.T) {
	log := testLogger()
	st := (*settingsstore.Store)(nil)

	// Invalid specs are skipped.
	tools, clients := agentbuild.ConnectMCP(t.Context(), log, []string{"nonsense", "x="}, st, nil)
	if len(tools) != 0 || len(clients) != 0 {
		t.Fatalf("invalid specs = %d tools", len(tools))
	}

	// A stdio server that exits immediately fails initialization.
	tools, clients = agentbuild.ConnectMCP(t.Context(), log, []string{"dead=exit 0"}, st, nil)
	if len(tools) != 0 || len(clients) != 0 {
		t.Fatalf("dead server = %d tools", len(tools))
	}

	// An HTTP endpoint that is unreachable fails initialization.
	tools, clients = agentbuild.ConnectMCP(t.Context(), log, []string{"web=http://127.0.0.1:1/mcp"}, st, nil)
	if len(tools) != 0 || len(clients) != 0 {
		t.Fatalf("unreachable http = %d tools", len(tools))
	}
}
