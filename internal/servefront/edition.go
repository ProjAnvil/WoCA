// edition.go declares the edition seam: the optional enterprise halves a
// serve form may inject (observability, authn, message plane, run loop,
// nacos registry). The zero Edition keeps the personal posture — every
// field nil means the serve path runs its plain-core default.

package servefront

import (
	"context"
	"io/fs"
	"net/http"

	"github.com/projanvil/woca/engine/agent"
	"github.com/projanvil/woca/internal/fsb"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/runstate"
	"github.com/projanvil/woca/internal/server"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

// Observability is the enterprise-edition observability seam (design §12.3):
// OTel providers, /healthz + /metrics endpoints, and RED recording around
// the HTTP handler. It is implemented by internal/ee/obs (OTel SDK) and linked
// only by server entry points; the personal edition passes nil and keeps
// the zero-dependency local telemetry sink (§5.2).
type Observability interface {
	// Install initializes providers and chains the OTel sink behind the
	// sink currently installed as the telemetry default (local logs stay
	// first, §6.5.3). Called before the agent build so startup spans are
	// captured.
	Install(ctx context.Context) error
	// Wrap adds /healthz + /metrics and RED recording around h. Applied to
	// the startup placeholder too, so K8s probes pass while the agent
	// builds (the same window /api/health already covers).
	Wrap(h http.Handler) http.Handler
	// Shutdown flushes and stops providers.
	Shutdown(ctx context.Context) error
	// SetRunState pushes the role's active/queued run counts into the
	// service gauges (internal/ee/obs implements it).
	SetRunState(active, queued int64)
}

// Edition bundles the enterprise subsystems a server-role entry point
// (woca-scheduler) attaches to the shared serve path. Every field is
// optional; the personal edition (cmd/woca) runs with the zero Edition and
// each nil keeps the corresponding personal-edition posture. The
// enterprise implementations live under internal/ee — this package (and
// the whole core tree) never imports them.
type Edition struct {
	// Obs builds the observability assembly at command time, so provider
	// setup errors surface as normal command errors. Nil keeps the
	// zero-dependency local telemetry sink (§5.2).
	Obs func(ctx context.Context) (Observability, error)
	// Authn builds the API-key authn provider plus the native-client
	// credential surface over the settings store (the multi-tenant
	// posture). Required for --auth apikey; nil makes that mode an error.
	Authn func(st *settingsstore.Store) (authn.Provider, server.NativeAuth, error)
	// Plane builds the run-dispatch message plane reading its config live
	// from the settings store, including the config-plane wake channel.
	// Nil keeps pure-PG dispatch (poll-only, no NATS overlay).
	Plane func(st *settingsstore.Store, log zerolog.Logger) server.MsgPlane
	// FS overrides the workspace folder-browser service (product design
	// §4.1). Nil wires the default: roots from WOCA_FS_ROOTS (home when
	// unset), permissive — whole-filesystem browsing — only on loopback
	// binds (§4.3: the loopback posture keeps today's local behavior).
	FS *fsb.Service
	// Routes mounts edition-specific routes onto the API mux after the
	// authn provider is built (the bridge login/logout routes need it).
	// Nil mounts nothing.
	Routes func(mux *http.ServeMux, provider authn.Provider)
	// Handler receives the fully-built server handler (auth middleware
	// and all) once the agent build completes — the bridge's scenario-
	// four tunnel executes edge-parked client requests against exactly
	// this stack. Nil ignores it.
	Handler func(h http.Handler)
	// OnSettings receives the settings store right before the server is
	// assembled — in every auth posture (local included), so edition
	// subsystems that are not auth-dependent (the bridge's cloud-access
	// channel) exist even on loopback-trust bridges. Nil ignores it.
	OnSettings func(st *settingsstore.Store)
	// PreBuildConfig runs inside the agent build, after the settings store
	// opens but before any setting is read or any build-time connection
	// opens — the bridge installs its managed overlay here with one
	// blocking initial config pull, so config-delivered storage/memory
	// coordinates are effective when the backends build. The hook's own
	// failures are logged, never fatal. Nil does nothing.
	PreBuildConfig func(ctx context.Context, st *settingsstore.Store, log zerolog.Logger)
	// ObservabilityConsoleManaged marks editions whose observability
	// configuration is owned by the enterprise console even when their
	// auth posture is local-trust (the bridge: its users are enterprise
	// users, and the config plane delivers the plugin settings). Serve
	// rejects user writes of the observability plugin keys there.
	ObservabilityConsoleManaged bool
	// Nacos states the enterprise registry assembly (the full-stack
	// posture): when set, the serve path registers with nacos and takes
	// its configuration from the delivered pack — fail-closed, the
	// process does not start without the registry, and the PG settings
	// watcher is replaced by the pack subscription. Nil keeps the
	// personal/bridge posture (local settings watcher).
	Nacos *NacosAssembly

	// Static is the frontend filesystem the entry point injects: the
	// personal edition and the bridge embed web/dist; headless API roles
	// (woca-scheduler) pass nil and serve a pageless API. This package never
	// imports the embedded frontend — the form split happens at assembly.
	Static fs.FS

	// AnonymousAPIPaths / HostGateExemptPrefixes declare the form's
	// bootstrap exchanges and session surfaces (see server.Config). The
	// entry point that assembles the edition states them next to the
	// routes it mounts; core and servefront stay vocabulary-free.
	AnonymousAPIPaths      []string
	HostGateExemptPrefixes []string
	// StreamReauth revalidates open streams' credentials (revocation
	// closing; see server.Config). Entry points whose auth provider can
	// distinguish revocations supply it.
	StreamReauth func(credential string) error
	// Start runs edition-specific background loops once the agent build
	// finished and the settings store is open (the bridge's gateway
	// channel: enrollment, config pull, heartbeats). It runs in its own
	// goroutine until the serve context ends; nil does nothing.
	// Start runs after the main listener is up (optional; goroutine). The
	// obs instance is handed over so extra listeners mount the same
	// healthz/metrics plane and the HTTP span middleware — one observability
	// identity per process instead of per-listener ad-hoc setups.
	Start func(ctx context.Context, obs Observability, st *settingsstore.Store, log zerolog.Logger)
	// RunLoop starts the edition's embedded run-execution loop (the
	// scheduler role: this process also claims dispatched runs off the
	// shared queue). It runs in its own goroutine until the serve context
	// ends, after the registry posture settled at startup's tail. Nil keeps
	// the personal posture — runs execute in-process, nothing claims the
	// queue.
	RunLoop func(ctx context.Context, deps RunLoopDeps)
	// Audit receives sensitive-operation events (run creation, workspace
	// writes) with the acting identity — the bridge wires it to its local
	// audit trail (product design R5). Nil skips auditing.
	Audit func(actor, action, detail string)
	// ModelCatalog overrides the local preset list for deployments whose
	// authoritative model catalog lives behind another plane (nil = the
	// local database).
	ModelCatalog func(ctx context.Context) ([]wocadb.ModelPreset, error)
	// ResolveModel resolves a preferred model against the authoritative
	// catalog, returning the preset and its credential when authorized
	// (nil = resolve against the local database).
	ResolveModel func(ctx context.Context, id, provider, model string) (wocadb.ModelPreset, string, bool)

	// SandboxEnabled reports live whether a sandbox backend is enabled
	// (server.Config.SandboxEnabled; design §10.2 M-3). The enterprise
	// entry injects a query against the materialized sandbox_backends
	// table — this package stays enterprise-free. Nil keeps the personal
	// posture: the process-level sandbox flag (WOCA_SANDBOX_ENDPOINT)
	// decides.
	SandboxEnabled func() bool

	// SandboxEndpoint returns the enabled sandbox backend's endpoint live
	// ("" = none; server.Config.SandboxEndpoint). The enterprise entry
	// closes over the materialized sandbox_backends table — this package
	// stays enterprise-free, the field is a pure func() string signature.
	// When the off-host posture is active, session creation calls the
	// backend's executor proxy to allocate-or-bind sandbox workspace
	// identities and dispatched runs carry them in runs.workspace_id. Nil
	// keeps the personal posture: sessions never bind.
	SandboxEndpoint func() string

	// WorkspaceRoot is the executor volume root (EE sandbox plane;
	// server.Config.WorkspaceRoot): when set, the workspace file surfaces
	// resolve session → workspace id → <root>/<id> and never serve paths
	// outside the volume, and the folder browser jails to it. Empty keeps
	// the personal posture unchanged.
	WorkspaceRoot string

	// obs carries the built Observability from the cobra RunE into
	// ServeWithEdition (unexported; callers pass only the factories).
	obs Observability
}

// RunLoopDeps is what the serve path hands an edition's embedded run loop
// (Edition.RunLoop): the built agent, the settings store and the run ledger
// the loop claims from, the dispatch message plane (nil keeps the poll-only
// cadence), the shared session directory, the observability assembly and
// the logger. The loop implementation lives under internal/ee (the
// scheduler's embedded worker loop); this package stays enterprise-free —
// it only carries the pieces every posture agrees on.
type RunLoopDeps struct {
	Agent      *agent.Agent
	Settings   *settingsstore.Store
	Ledger     *runstate.Ledger
	Plane      server.MsgPlane
	SessionDir string
	Obs        Observability
	Log        zerolog.Logger
	// NacosGeneration, when set, reports the registry runtime's last
	// applied config generation — the loop's capability heartbeat carries
	// it so the config plane sees this scheduler live at its current pack.
	// Nil (no registry posture) keeps the heartbeat's generation empty.
	NacosGeneration func() string
}
