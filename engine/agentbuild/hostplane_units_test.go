package agentbuild

import (
	"testing"

	"github.com/projanvil/woca/engine/mcp"
)

// The host posture resolves the three documented ways (spec 2026-12-09
// §6.3): config root (imports off), import-free (no host layers), and
// the CLI default.
func TestResolveHostEnv(t *testing.T) {
	env := resolveHostEnv(&Options{ConfigRoot: "/srv/root"})
	if env.home != "/srv/root" || env.imports {
		t.Fatalf("config root: %+v", env)
	}
	if got := env.wocaRoot(); got != "/srv/root/.woca" {
		t.Fatalf("wocaRoot = %q", got)
	}
	if got := env.userSettingsPath(); got != "/srv/root/.woca/settings.json" {
		t.Fatalf("userSettingsPath = %q", got)
	}

	env = resolveHostEnv(&Options{NoHostImports: true})
	if env.home != "" || env.imports {
		t.Fatalf("no host imports: %+v", env)
	}
	if got := env.wocaRoot(); got != "" || env.userSettingsPath() != "" {
		t.Fatalf("bare posture must carry no host paths: %q/%q", got, env.userSettingsPath())
	}

	env = resolveHostEnv(&Options{})
	if env.home == "" || !env.imports {
		t.Fatalf("default posture: %+v", env)
	}
}

// CommandWithEnv renders env assignments ahead of the quoted command
// line, sorted for determinism.
func TestCommandWithEnv(t *testing.T) {
	got := mcp.CommandWithEnv(map[string]string{"B": "2", "A": "1 x"}, "run", []string{"--flag", "two words"})
	want := "A='1 x' B=2 run --flag 'two words'"
	if got != want {
		t.Fatalf("CommandWithEnv = %q, want %q", got, want)
	}
}

// The structured MCP specs validate every malformed shape.
func TestMCPServerSpecValidate(t *testing.T) {
	if err := (MCPServerSpec{Name: "s", Transport: MCPStdio, Command: "c"}).Validate(); err != nil {
		t.Fatalf("valid stdio rejected: %v", err)
	}
	if err := (MCPServerSpec{Name: "s", Transport: MCPHTTP, URL: "https://x"}).Validate(); err != nil {
		t.Fatalf("valid http rejected: %v", err)
	}
	for _, spec := range []MCPServerSpec{
		{Name: "s"},
		{Name: "s", Transport: MCPStdio},
		{Name: "s", Transport: MCPHTTP},
		{Name: "s", Transport: "sse"},
		{Name: "s", Transport: "nope"},
	} {
		if err := spec.Validate(); err == nil {
			t.Fatalf("Validate(%+v) accepted a malformed spec", spec)
		}
	}
}
