package agentbuild

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/mcp"
	"github.com/projanvil/woca/engine/platform/executor"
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

	// The marketplace-plugin root follows the posture (issue #1 item 3):
	// re-rooted under ConfigRoot, absent import-free.
	if got := (hostEnv{home: "/srv/root"}).pluginsRoot(); got != "/srv/root/.woca/plugins" {
		t.Fatalf("pluginsRoot = %q", got)
	}
	if got := (hostEnv{}).pluginsRoot(); got != "" {
		t.Fatalf("import-free pluginsRoot = %q, want none", got)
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
	if err := (MCPServerSpec{Name: "s", Transport: MCPSSE, URL: "https://x/sse"}).Validate(); err != nil {
		t.Fatalf("valid sse rejected: %v", err)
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

// An Optional spec that cannot connect is skipped with a warning; a
// required one still fails the connect (issue #1 item 5). Malformed
// specs stay hard failures under Optional too.
func TestConnectMCPStructuredOptionalSkips(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	x := executor.NewLocal()
	bad := MCPServerSpec{Name: "bad", Transport: MCPStdio, Command: "exit 1"}

	if _, _, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{bad}, nil, x); err == nil {
		t.Fatal("a required broken server must fail the connect")
	}

	bad.Optional = true
	tools, clients, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{bad}, nil, x)
	if err != nil {
		t.Fatalf("an optional broken server must be skipped, not fail: %v", err)
	}
	if len(tools) != 0 || len(clients) != 0 {
		t.Fatalf("skipped server must contribute nothing: %d tools, %d clients", len(tools), len(clients))
	}

	bad.Optional = true
	bad.Command = ""
	if _, _, err := ConnectMCPStructured(ctx, zerolog.Nop(), []MCPServerSpec{bad}, nil, x); err == nil {
		t.Fatal("Validate errors must stay hard failures under Optional")
	}
}
