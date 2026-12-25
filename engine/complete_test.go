// Complete's option contract (issue #3): the one-shot lane takes model
// options only. Every session-plane option is rejected by name — never
// silently ignored, so a host cannot mistake unloaded options (skills,
// tools, prompts) for loaded ones.
package engine

import (
	"context"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	lgcheckpoint "github.com/projanvil/langchain-golang/langgraph/checkpoint"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/permissions"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/engine/tools"
)

// inertProbePlugin is a minimal Plugin stand-in for the option table.
type inertProbePlugin struct{}

func (inertProbePlugin) Name() string { return "probe" }

// TestCompleteRejectsSessionPlaneOptions: Given every session-plane
// option alongside a host model, When Complete runs, Then each is refused
// by name (the error cites Complete and the canonical option) — the fix
// for the silent no-ops (issue #3) — while the model lane (provider
// strings plus generation parameters) passes untouched.
func TestCompleteRejectsSessionPlaneOptions(t *testing.T) {
	model := WithChatModel(echoModel("READY")) // the honored lane
	cases := []struct {
		name string
		want string // option name the error must cite (canonical field name)
		opt  Option
	}{
		{"WithFallbackModel", "WithFallbackModel", WithFallbackModel("m")},
		{"WithSystemPrompt", "WithSystemPrompt", WithSystemPrompt("extra")},
		// Both prompt constructors set the same field; the error names the
		// field's canonical option.
		{"WithSystemPromptFrom", "WithSystemPrompt", WithSystemPromptFrom(StaticPrompt("verbatim"))},
		{"WithTools", "WithTools", WithTools(Use("Read")...)},
		{"WithToolRegistry", "WithToolRegistry", WithToolRegistry(tools.NewEmptyRegistry(t.TempDir(), nil))},
		{"WithoutBuiltinTools", "WithoutBuiltinTools", WithoutBuiltinTools()},
		{"WithMCPServers", "WithMCPServers", WithMCPServers("srv=dummy")},
		{"WithMCPServerSpecs", "WithMCPServerSpecs", WithMCPServerSpecs(agentbuild.MCPServerSpec{Name: "srv"})},
		{"WithPermissionMode", "WithPermissionMode", WithPermissionMode("default")},
		{"WithPermissionRules", "WithPermissionRules", WithPermissionRules(permissions.Rules{Allow: []string{"kb_search"}})},
		{"WithAllowCommands", "WithAllowCommands", WithAllowCommands("ls")},
		{"WithDenyCommands", "WithDenyCommands", WithDenyCommands("rm")},
		{"WithMaxTurns", "WithMaxTurns", WithMaxTurns(3)},
		{"WithMaxToolRounds", "WithMaxToolRounds", WithMaxToolRounds(3)},
		{"WithOutputTokenBudget", "WithOutputTokenBudget", WithOutputTokenBudget(1000)},
		{"WithWallClockTimeout", "WithWallClockTimeout", WithWallClockTimeout(time.Second)},
		{"WithIdleTimeout", "WithIdleTimeout", WithIdleTimeout(time.Second)},
		{"WithInterruptHandler", "WithInterruptHandler", WithInterruptHandler(func(context.Context, Interrupt) (any, error) { return nil, nil })},
		{"WithDeferredInterrupts", "WithDeferredInterrupts", WithDeferredInterrupts()},
		{"WithMemoryEngine", "WithMemoryEngine", WithMemoryEngine(memory.NewInMemory())},
		{"WithoutMemory", "WithoutMemory", WithoutMemory()},
		{"WithCheckpointSaver", "WithCheckpointSaver", WithCheckpointSaver(&lgcheckpoint.MemorySaver{})},
		{"WithLogOutput", "WithLogOutput", WithLogOutput(io.Discard)},
		{"WithLogLevel", "WithLogLevel", WithLogLevel("info")},
		{"WithWorkdir", "WithWorkdir", WithWorkdir(t.TempDir())},
		{"WithCheckpointDir", "WithCheckpointDir", WithCheckpointDir(t.TempDir())},
		{"WithSandbox", "WithSandbox", WithSandbox("http://sandbox", "k")},
		{"WithAutoCompact", "WithAutoCompact", WithAutoCompact(1000)},
		{"WithoutAutoCompact", "WithoutAutoCompact", WithoutAutoCompact()},
		{"WithSettingsStore", "WithSettingsStore", WithSettingsStore(settings.None{})},
		{"WithPlugins", "WithPlugins", WithPlugins(inertProbePlugin{})},
		{"WithTelemetry", "WithTelemetry", WithTelemetry(&captureSink{})},
		{"WithConfigRoot", "WithConfigRoot", WithConfigRoot(t.TempDir())},
		{"WithoutHostImports", "WithoutHostImports", WithoutHostImports()},
		{"WithStreamDeltas", "WithStreamDeltas", WithStreamDeltas()},
		{"WithStatelessTurns", "WithStatelessTurns", WithStatelessTurns()},
		{"WithThreadID", "WithThreadID", WithThreadID("thread-1")},
		{"WithTranscript", "WithTranscript", WithTranscript([]Message{{Role: "user", Content: "prior"}})},
	}
	for _, tc := range cases {
		_, err := Complete(t.Context(), "s", "u", model, tc.opt)
		if err == nil {
			t.Errorf("%s: Complete accepted a session-plane option", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), "Complete") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error must name Complete and the option, got %q", tc.name, err)
		}
	}

	// The model lane is untouched: provider strings plus generation
	// parameters over a host model all pass.
	out, err := Complete(t.Context(), "terse", "say READY",
		WithModelSpec(DefaultAnthropic), WithAPIKey("k"), model,
		WithMaxTokens(64), WithThinkingBudget(0), WithTemperature(0.2))
	if err != nil {
		t.Fatalf("model-only options must pass: %v", err)
	}
	if out != "READY" {
		t.Fatalf("Complete = %q", out)
	}
}

// TestCompleteCoversAllOptionsFields is the drift guard: Given every
// exported leaf of Options via reflection, When each leaf is checked
// against Complete's honored set and completeInertOptions' covered set,
// Then every leaf is claimed by exactly one (and both sets stay free of
// vanished fields) — when Options grows a field, this test fails until
// one of the two claims it, so a new option can never silently no-op
// again.
func TestCompleteCoversAllOptionsFields(t *testing.T) {
	// Leaves Complete honors without complaint.
	honored := map[string]bool{
		"Model.Name": true, "Model.Provider": true, "Model.APIKey": true,
		"Model.BaseURL": true, "Model.Model": true,
		"MaxTokens": true, "ThinkingBudget": true, "Temperature": true,
	}
	// Leaves completeInertOptions names an option for. SandboxAPIKey has
	// no standalone option — it rides WithSandbox's gate.
	covered := map[string]string{
		"Model.FallbackModel":      "WithFallbackModel",
		"Prompt":                   "WithSystemPrompt",
		"Tools":                    "WithTools",
		"ToolRegistry":             "WithToolRegistry",
		"NoBuiltinTools":           "WithoutBuiltinTools",
		"MCPServers":               "WithMCPServers",
		"MCPServerSpecs":           "WithMCPServerSpecs",
		"A2A":                      "WithAgent2Agent",
		"Permission.Mode":          "WithPermissionMode",
		"Permission.Rules":         "WithPermissionRules",
		"Permission.AllowCommands": "WithAllowCommands",
		"Permission.DenyCommands":  "WithDenyCommands",
		"Limits.MaxTurns":          "WithMaxTurns",
		"Limits.MaxToolRounds":     "WithMaxToolRounds",
		"Limits.OutputTokenBudget": "WithOutputTokenBudget",
		"Limits.WallClock":         "WithWallClockTimeout",
		"Limits.IdleTimeout":       "WithIdleTimeout",
		"Interrupts.Handler":       "WithInterruptHandler",
		"Interrupts.Deferred":      "WithDeferredInterrupts",
		"Memory.Engine":            "WithMemoryEngine",
		"Memory.Disabled":          "WithoutMemory",
		"Storage.Saver":            "WithCheckpointSaver",
		"Logging.Output":           "WithLogOutput",
		"Logging.Level":            "WithLogLevel",
		"Workdir":                  "WithWorkdir",
		"CheckpointDir":            "WithCheckpointDir",
		"Sandbox":                  "WithSandbox",
		"SandboxAPIKey":            "WithSandbox",
		"AutoCompactThreshold":     "WithAutoCompact",
		"AutoCompactDisabled":      "WithoutAutoCompact",
		"Settings":                 "WithSettingsStore",
		"Plugins":                  "WithPlugins",
		"Telemetry":                "WithTelemetry",
		"Middlewares":              "WithMiddleware",
		"ConfigRoot":               "WithConfigRoot",
		"NoHostImports":            "WithoutHostImports",
		"StreamDeltas":             "WithStreamDeltas",
		"Stateless":                "WithStatelessTurns",
		"ThreadID":                 "WithThreadID",
		"SeedTranscript":           "WithTranscript",
	}

	enginePkg := reflect.TypeOf(Options{}).PkgPath()
	var leaves []string
	var walk func(ty reflect.Type, prefix string)
	walk = func(ty reflect.Type, prefix string) {
		for i := 0; i < ty.NumField(); i++ {
			f := ty.Field(i)
			if !f.IsExported() {
				continue
			}
			path := prefix + f.Name
			// Recurse one struct level for the engine's own grouped
			// specs; foreign structs (permissions.Rules) are leaves.
			if f.Type.Kind() == reflect.Struct && f.Type.PkgPath() == enginePkg {
				walk(f.Type, path+".")
				continue
			}
			leaves = append(leaves, path)
		}
	}
	walk(reflect.TypeOf(Options{}), "")

	for _, leaf := range leaves {
		if honored[leaf] {
			continue
		}
		if _, ok := covered[leaf]; !ok {
			t.Errorf("Options.%s is neither honored by Complete nor rejected by completeInertOptions — one of the two must claim it", leaf)
		}
	}
	seen := map[string]bool{}
	for _, leaf := range leaves {
		seen[leaf] = true
	}
	for leaf := range honored {
		if !seen[leaf] {
			t.Errorf("honored leaf %q no longer exists on Options", leaf)
		}
	}
	for leaf := range covered {
		if !seen[leaf] {
			t.Errorf("covered leaf %q no longer exists on Options", leaf)
		}
	}
}
