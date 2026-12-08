// Package assembly is the woca binaries' default assembly layer: it opens
// the wocadb-backed settings store, builds the default storage backends and
// the LadyM memory engine, and hands the composition root (agentbuild — the
// engine core) fully injected options. The engine package and its hosts
// never link this; only the woca command binaries and the serve forms do.
package assembly

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/projanvil/woca/internal/agentbuild"
	"github.com/projanvil/woca/internal/config"
	"github.com/projanvil/woca/internal/pluginrt"
	"github.com/projanvil/woca/internal/server"
	"github.com/projanvil/woca/internal/session"
	"github.com/projanvil/woca/internal/settings/store"
)

// BaseServerConfig returns the shared base for every server.Config assembly
// (arch-cleanup 2026-11-08 F2): the fields the two former hand-built
// construction sites — the TUI /web embedded UI (cmd/woca) and the serve
// deployment form (internal/servefront) — set identically. Both start here
// and override only their form specifics, so a new shared field cannot drift
// between the two web surfaces again.
//
// st is the concrete settings store the assembly layer opened (server.Config
// needs the full store surface — settings UI writes, the state DB handle);
// it is the same instance injected into the build.
//
// ActivityAPI defaults to true: the personal single-process posture serves
// the session-activity surface from this process's agent. A deployment form
// whose sessions run elsewhere (queue dispatch) overrides it to false so the
// activity endpoints answer 501 instead of an empty panel.
//
// Fields deliberately NOT set here, with their owners:
//   - Static: each form wires its own frontend (the TUI and the personal
//     serve command embed webdist; headless API roles serve none).
//   - SessionDir's WOCA_SESSION_DIR override: servefront's shared-session
//     deployments resolve it; the base keeps the personal default
//     (<session.DefaultDir>/sessions), which servefront overrides.
//   - The serve-form specifics (Auth, Authz, NativeAuth, RunLedger,
//     DispatchToQueue, RunsOffHost, Sandbox*, WorkspaceRoot, MsgPlane,
//     GrafanaURL, FS, Audit, Extras, AnonymousAPIPaths,
//     HostGateExemptPrefixes, StreamReauth, ModelCatalog, ResolveModel):
//     servefront layers these over the base.
//
// Call after BuildAgent has fully assembled the App.
func BaseServerConfig(ap *agentbuild.App, st *store.Store) server.Config {
	sessionDir := ""
	if d := session.DefaultDir(); d != "" {
		sessionDir = filepath.Join(d, "sessions")
	}
	return server.Config{
		Agent:        ap.Agent,
		Logger:       ap.Log,
		SessionDir:   sessionDir,
		WorkDir:      ap.Cfg.WorkDir,
		Settings:     st,
		Memory:       ap.Memory,
		MemoryEngine: ap.MemEngine,
		RebuildMemory: func() error {
			return ap.RebuildMemory()
		},
		RebuildModel: func() error {
			return ap.RebuildModel()
		},
		CfgLive:           func() config.Config { return ap.CurrentCfg() },
		SetThinkingBudget: ap.SetThinkingBudget,
		Quota:             ap.FetchQuota,
		ApplyClaudeEnv:    ap.ApplyClaudeEnv,
		Plugins: func(enabled []string) []pluginrt.Status {
			return ap.PluginMgr.Statuses(enabled)
		},
		InstallPlugin: func(ctx context.Context, name string, reinstall bool) error {
			if reinstall {
				return ap.PluginMgr.Reinstall(ctx, name)
			}
			return ap.PluginMgr.Install(ctx, name)
		},
		// Session activity surface: on by default — the personal posture
		// serves it from this process's agent (see the doc comment).
		ActivityAPI: true,
	}
}

// shared base owns (see BaseServerConfig). It lives here, next to the base
// literal it mirrors, so the list cannot drift from the guards that pin it:
// agentbuild's TestBaseServerConfigFieldCoverage (which fails when the base
// literal and this list disagree) and servefront's cross-form consistency
// test both consume it via SharedBaseConfigFields. Static is deliberately
// absent (each form wires its own frontend); MemoryEngine and SessionDir may
// legitimately hold their zero value.
var sharedBaseConfigFields = []string{
	"Agent", "Logger", "SessionDir", "WorkDir", "Settings", "Memory",
	"MemoryEngine", "RebuildMemory", "RebuildModel", "CfgLive",
	"SetThinkingBudget", "Quota", "ApplyClaudeEnv", "Plugins",
	"InstallPlugin", "ActivityAPI",
}

// SharedBaseConfigFields returns the server.Config field names owned by the
// shared base (BaseServerConfig) — the set every deployment form must agree
// on (arch-cleanup 2026-11-08 F2). The returned slice is a copy; iterating
// it is the supported use, and mutating it does not affect the base.
func SharedBaseConfigFields() []string {
	return slices.Clone(sharedBaseConfigFields)
}
