// build.go is the binaries' composition layer: Options (flags included)
// and BuildAgent, which opens the settings store, builds storage backends
// and the LadyM memory engine, and runs the composition root.

package assembly

import (
	"context"
	"fmt"
	"os"

	"github.com/projanvil/langchain-golang/core/language"
	"github.com/rs/zerolog"
	"github.com/spf13/pflag"

	"github.com/projanvil/woca/engine/agentbuild"
	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/memory"
	"github.com/projanvil/woca/engine/settings"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/workflow"
	partnerLadyM "github.com/projanvil/woca/partners/memory/ladym"
)

// Options carries the woca binaries' agent configuration: the composition
// root's options plus the fields the assembly layer owns (the settings
// database target, the managed-settings overlay, the pre-build settings
// hook, and the multi-tenant memory constraint).
type Options struct {
	agentbuild.Options

	DB              string // sqlite path, postgres:// DSN, or "none"
	ManagedSettings string // enterprise managed settings file
	// OnSettingsReady runs once the settings store exists but before any
	// setting is read or any build-time connection opens — the bridge form
	// installs its managed overlay here with a blocking initial config
	// pull, so the postgres/remote-memory coordinates the config plane
	// delivers are already effective when the storage backends build. An
	// error is logged and never fatal: standalone operation must survive a
	// dead channel.
	OnSettingsReady func(ctx context.Context, st *settingsstore.Store) error
	// EnterpriseMemory marks a multi-tenant deployment (serve --auth
	// apikey). The embedded ladyM engine is then forbidden: memory is the
	// remote ladyM enterprise client or none.
	EnterpriseMemory bool
}

// NewOptions returns the default posture of the assembly layer.
func NewOptions() Options {
	return Options{Options: agentbuild.NewOptions()}
}

// RegisterFlags binds every option to fl (the root command's persistent
// flags): the composition root's fields plus the assembly-owned ones.
func RegisterFlags(fl *pflag.FlagSet, o *Options) {
	agentbuild.RegisterFlags(fl, &o.Options)
	fl.StringVar(&o.ManagedSettings, "managed-settings", "", "enterprise managed settings file (overrides and locks settings; env WOCA_MANAGED_SETTINGS)")
	fl.StringVar(&o.DB, "db", "", "settings database: sqlite path, postgres:// DSN, or \"none\" (default ~/.woca/woca.db; env WOCA_DB)")
}

// BuildAgent is the woca binaries' composition: open the settings store
// (managed overlay, pre-build hook), build the storage backends and the
// LadyM memory engine, and run the composition root fully injected. The
// returned store is the concrete settings handle server forms reuse.
func BuildAgent(ctx context.Context, opts Options, base zerolog.Logger) (*agentbuild.App, *settingsstore.Store, error) {
	// Component attribution: the assembly's own lines (settings open,
	// storage backends, memory builder) carry component=assembly; the
	// composition root below stamps its own on the base it receives.
	log := logging.Component(base, "assembly")
	st := openSettings(ctx, opts, log)
	dbSettings := settings.Default()
	if st != nil {
		dbSettings = st.Load()
	}

	// Guard the typed-nil trap: a nil *store.Store boxed into the interface
	// is non-nil there and would bypass the none-posture normalization.
	if st != nil {
		opts.Options.Settings = st
	}
	opts.Options.CheckpointSaver = openStorageBackends(ctx, opts.Options, dbSettings, st, log)
	opts.Options.MemoryBuilder = ladyMBuilder(opts, log)

	// Dynamic workflows (workflows.enabled, restart-class like
	// apps-enabled): the tool registers in the main agent's toolset only —
	// workflow tasks run as derived conversations, there is no nesting.
	// The model-call gate (models.max-concurrent, also restart-class —
	// middleware freezes at assembly) queues over-cap model calls.
	var wf *workflow.Handles
	if dbSettings.WorkflowsEnabled {
		wf = workflow.NewHandles()
		opts.Options.ExtraTools = append(opts.Options.ExtraTools, workflow.RunTool(wf))
	}
	if gate := workflow.NewModelGate(dbSettings.ModelsMaxConcurrent); gate != nil {
		opts.Options.Middlewares = append(opts.Options.Middlewares, gate)
	}

	ap, err := agentbuild.BuildAgent(ctx, opts.Options, base)
	if err != nil {
		return nil, st, err
	}
	if wf != nil {
		var journal workflow.Journal
		if st != nil {
			journal = workflow.NewDBJournal(st.DB())
		}
		// Workflow task conversations run on their OWN agent assembly:
		// a task executes inside the WorkflowRun tool call, and invoking
		// the serving agent re-entrantly deadlocks its executing graph.
		// The dedicated assembly shares the settings store, workspace,
		// and executor posture; its threads key wf-<run>-<agent>.
		wap, werr := agentbuild.BuildAgent(ctx, opts.Options, base)
		if werr != nil {
			return nil, st, fmt.Errorf("workflow agent assembly: %w", werr)
		}
		wf.Bind(wap.Agent.Invoke, wap.Exec, st, journal, wap.Workdir)
		// Settings-driven rebuilds reach the workflow assembly too: it
		// captured its model at boot, and a provider/model change must
		// hot-swap it exactly like the serving agent.
		ap.Rebuild = append(ap.Rebuild, wap.RebuildModel, wap.RebuildMemory)
		// Tear the workflow assembly down with the serving one.
		ownTeardown := ap.Teardown
		ap.Teardown = append(ownTeardown, func() {
			wap.PluginMgr.Close()
			wap.Agent.Close()
		})
	}
	return ap, st, nil
}

// openSettings is the assembly's first phase: open the settings database,
// apply the managed-settings overlay, run the edition pre-build hook (the
// bridge's blocking config pull — it must land before any setting is read),
// and load the effective settings. A missing database degrades to the none
// posture (the harness must always come up).
func openSettings(ctx context.Context, opts Options, log zerolog.Logger) *settingsstore.Store {
	dbTarget := opts.DB
	if dbTarget == "" {
		dbTarget = os.Getenv("WOCA_DB")
	}
	st, err := settingsstore.Open(dbTarget)
	if err != nil {
		log.Warn().Err(err).Msg("settings database unavailable; continuing without persisted settings")
		st = nil
	}
	// Enterprise managed settings: override and lock (highest precedence).
	if managed := ManagedSettingsPath(opts.ManagedSettings); managed != "" {
		if m, err := settings.LoadManaged(managed); err != nil {
			log.Warn().Err(err).Msg("managed settings file unreadable; ignoring")
		} else {
			st.SetManaged(m)
			log.Info().Str("path", managed).Msg("managed settings applied")
		}
	}
	if opts.OnSettingsReady != nil && st != nil {
		if err := opts.OnSettingsReady(ctx, st); err != nil {
			log.Warn().Err(err).Msg("pre-build settings hook failed; continuing")
		}
	}
	return st
}

// managedSettingsPath resolves the enterprise managed-settings file: flag →
// env → /etc/woca/managed-settings.json when present.
func ManagedSettingsPath(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := os.Getenv("WOCA_MANAGED_SETTINGS"); v != "" {
		return v
	}
	if _, err := os.Stat("/etc/woca/managed-settings.json"); err == nil {
		return "/etc/woca/managed-settings.json"
	}
	return ""
}

// ladyMBuilder returns the default MemoryBuilder: the embedded LadyM engine
// (personal) or the remote client, with the multi-tenant constraint that
// forbids the embedded engine on enterprise deployments.
func ladyMBuilder(opts Options, log zerolog.Logger) func(agentbuild.MemoryInput) (memory.Engine, error) {
	return func(in agentbuild.MemoryInput) (memory.Engine, error) {
		if in.Settings.MemoryEngine == settings.MemoryEngineNone {
			return nil, nil
		}
		if in.Settings.MemoryEngine == settings.MemoryEngineRemote {
			// The ladyM service address and its data-plane credentials are
			// infrastructure config (design §12.2): environment values win
			// over the settings rows so deployments wire the endpoint
			// without seeding the database, while personal editions keep
			// using settings.
			var pass string
			if in.Secrets != nil {
				pass = in.Secrets.GetSecret(settings.SecretLadyMAPIPassword)
			}
			rcfg := partnerLadyM.RemoteConfig{
				Endpoint: in.Settings.LadyMEndpoint,
				Username: in.Settings.LadyMAPIUsername,
				Password: pass,
			}
			if v := os.Getenv("WOCA_LADYM_ENDPOINT"); v != "" {
				rcfg.Endpoint = v
			}
			if v := os.Getenv("WOCA_LADYM_API_USERNAME"); v != "" {
				rcfg.Username = v
			}
			if v := os.Getenv("WOCA_LADYM_API_PASSWORD"); v != "" {
				rcfg.Password = v
			}
			return partnerLadyM.Remote(rcfg)
		}
		if opts.EnterpriseMemory {
			// The embedded engine keeps its database inside this process; a
			// multi-tenant deployment must not mix tenant memory into one
			// local store. Only the remote ladyM enterprise API (or none)
			// is allowed.
			return nil, fmt.Errorf("enterprise deployments require memory-engine remote (with ladym-endpoint) or none; the embedded ladyM engine is not available")
		}
		dbPath := partnerLadyM.ExpandHome(in.Settings.LadyMDBPath)
		if dbPath == "" {
			dbPath = partnerLadyM.DefaultDBPath()
		}
		secret := func(name string) string {
			if in.Secrets == nil {
				return ""
			}
			return in.Secrets.GetSecret(name)
		}
		return partnerLadyM.Engine(partnerLadyM.EngineConfig{
			DBPath:           dbPath,
			DefaultWorkspace: in.Workdir,
			Embedding:        in.Settings.LadyMEmbedding,
			EmbeddingModel:   in.Settings.LadyMEmbeddingModel,
			EmbeddingBaseURL: in.Settings.LadyMEmbeddingBaseURL,
			EmbeddingAPIKey:  secret(settings.SecretLadyMEmbeddingAPIKey),
			LLM:              in.Settings.LadyMLLM,
			ChatModel:        in.ChatModel,
			OpenAIKey:        secret(settings.SecretOpenAIAPIKey),
			OpenAIBaseURL:    in.Settings.OpenAIBaseURL,
		})
	}
}

// Compile-time interface checks: the concrete store satisfies the engine's
// Source, and the builder returns the engine's Engine.
var _ settings.Source = (*settingsstore.Store)(nil)

// ChatModel alias keeps the builder input signature stable for callers.
type ChatModel = language.ChatModel
