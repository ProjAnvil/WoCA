package assembly

import (
	"github.com/projanvil/woca/engine/agentbuild"
	"os"
	"path/filepath"
	"testing"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// Given a nil settings store, the runner reports the store as unavailable;
// given no --mcp spec for the requested server, it reports a configuration
// error; given a spec pointing at an unreachable endpoint, the OAuth flow
// fails.
func TestNewMcpAuthRunner(t *testing.T) {
	// nil store: helpful error.
	runner := agentbuild.McpAuthRunner(nil)
	if err := runner(t.Context(), "srv"); err == nil {
		t.Fatal("expected store-unavailable error")
	}

	home := isolateEnv(t)
	st, err := settingsstore.Open(filepath.Join(home, "woca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// No --mcp spec for the server in os.Args: configuration error.
	runner = agentbuild.McpAuthRunner(st)
	if err := runner(t.Context(), "srv"); err == nil {
		t.Fatal("expected not-configured error")
	}

	// With a spec pointing at an unreachable endpoint, the flow fails.
	oldArgs := os.Args
	os.Args = []string{"woca", "--mcp", "srv=http://127.0.0.1:1/mcp"}
	defer func() { os.Args = oldArgs }()
	if err := runner(t.Context(), "srv"); err == nil {
		t.Fatal("expected oauth failure")
	}
}
