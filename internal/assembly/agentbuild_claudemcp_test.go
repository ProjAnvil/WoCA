package assembly

import (
	"github.com/projanvil/woca/engine/agentbuild"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Given no selection and no materialized file, ClaudeMCPStartupSpecs returns
// no specs; given a .claude.json with two servers and a selection of alpha,
// only alpha's spec is returned; an empty selection keeps the previously
// materialized file, and unchecking everything clears it.
func TestClaudeMCPStartupSpecs(t *testing.T) {
	home := isolateEnv(t)
	root := filepath.Join(home, ".woca")

	// No selection and no materialized file: no specs.
	specs, err := agentbuild.ClaudeMCPStartupSpecs(root, nil)
	if err != nil || len(specs) != 0 {
		t.Fatalf("empty startup specs = %v %v", specs, err)
	}

	claudeJSON := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(`{
		"mcpServers": {
			"alpha": {"command": "echo", "args": ["a"]},
			"beta": {"command": "echo", "args": ["b"]}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	specs, err = agentbuild.ClaudeMCPStartupSpecs(root, []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || !strings.Contains(specs[0], "alpha=") {
		t.Fatalf("selected specs = %v", specs)
	}

	// Empty selection keeps the previously materialized file.
	specs, err = agentbuild.ClaudeMCPStartupSpecs(root, nil)
	if err != nil || len(specs) != 1 {
		t.Fatalf("kept specs = %v %v", specs, err)
	}

	// Unchecking everything clears the file.
	if _, err := agentbuild.SyncMCPConfig(root, nil); err != nil {
		t.Fatal(err)
	}
	specs, err = agentbuild.ClaudeMCPStartupSpecs(root, nil)
	if err != nil || len(specs) != 0 {
		t.Fatalf("cleared specs = %v %v", specs, err)
	}
}

// isolateEnv points HOME and XDG at temp dirs (the assembly test helper's
// shape, local copy for this package).
