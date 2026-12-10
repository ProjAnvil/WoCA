# The woca/engine Package: Interface-Only Embedding Core

Date: 2026-12-08
Status: implemented

## Problem

Upstream systems can already embed woca's graph agent through `woca/sdk`
(NewSession/Ask/Query), but the package drags the full default assembly into
every host: LadyM (and with it prometheus), the sqlite/postgres settings
database (wocadb, modernc.org/sqlite, pgx), and the sqlite/postgres checkpoint
savers. A host that wants to supply its own storage, memory, and observation
components has no injection points, and one that does not still pays the
dependency weight.

## Goal

Rename `sdk` → `engine` and make the embedding core carry **interfaces only**:

    go list -deps ./engine | grep -E "LadyM|modernc.org/sqlite|jackc/pgx|prometheus"

must be empty. Default implementations move behind an assembly layer that the
woca binaries (and only they) link.

## Non-goals

- No separate Go module: the import closure is computed per package; splitting
  packages inside this module is sufficient.
- No behavior change for the CLI/serve/bridge forms — same flags, same
  defaults, same test outcomes.
- The observation plane stays as is: `TelemetrySink` + process-global OTel are
  already host-owned surfaces; the prometheus edge lives inside LadyM and
  leaves with it.

## Design

### Package layout

    engine/                     (renamed from sdk/) — the embedding API
    internal/agentbuild         — the composition core; interfaces only
    internal/assembly           — NEW: default assembly linked by woca binaries
    internal/memory             — Engine interface + runtime + none
    internal/memory/ladym       — NEW: embedded + remote LadyM implementations
    internal/settings           — Settings values, constants, Store interface
    internal/settings/store     — NEW: the wocadb-backed Store implementation
    internal/store              — unchanged (database/sql only, stays in core)

`internal/assembly` owns what `BuildAgent` used to construct itself:
`openSettings` (settings.Open + managed overlay + OnSettingsReady),
`openStorageBackends` (checkpoint savers + the SQL memoryStore), and
`buildMemoryEngine` (embedded/remote LadyM, the enterprise constraint). It
exposes one entry: `assembly.BuildAgent(ctx, opts, log) (*agentbuild.App, error)`.
Every woca entry point (cmd/woca, woca-bridge, woca-scheduler, woca-worker,
servefront, ee/bridge) calls it instead of agentbuild.BuildAgent.

### Seam contracts

`agentbuild.Options` (and `engine.Options` re-exporting them):

- `ChatModel language.ChatModel` — a host-provided model instance short-
  circuits `config.BuildModel` (fallback/escalator still build from cfg).
- `Settings settings.Source` — replaces the `DB string` field. Nil means the
  none posture (today's `--db none`), already nil-guarded throughout.
- `MemoryEngine memory.Engine` — a fixed engine (host-supplied).
- `MemoryBuilder func(MemoryInput) (memory.Engine, error)` — the live-rebuild
  hook `App.RebuildMemory` calls on settings changes; assembly installs the
  LadyM builder. MemoryInput carries the settings snapshot, the chat model,
  and a secret-lookup func — no *settings.Store in the signature.
- `CheckpointSaver lgcheckpoint.Saver` — direct injection; the sqlite/postgres
  constructors move to assembly.

`settings.Source` (defined in the core settings package, implemented by
`settings/store.Store`) covers the surface agentbuild actually uses:
`Load/GetSecret/SetSecret/HasSecret/HasKey/SetManaged/Name`. `DB()` disappears
from the interface — only the storage assembly needed the raw handle.
`OnSettingsReady` moves to assembly (it runs between open and build).

The enterprise memory constraint (multi-tenant forbids the embedded engine)
moves with the LadyM builder into assembly — it governs the default
implementation, not the core.

### engine (the public API)

Rename plus the host-part options: `WithChatModel`, `WithTools`,
`WithSettingsStore`, `WithMemoryEngine`, `WithCheckpointSaver`. `WithDB` is
dropped — a host either passes a Source or runs the none posture.

**Engine/session shape (2026-12-09 revision)**: assembly and conversation
are decoupled. `New(opts...)` assembles the parts once and returns an
`Engine`; `Engine.Session(ctx)` opens a conversation on that shared
assembly (own transcript, own turn lock, own session hooks); `Engine.Close`
releases the assembly once. Concurrent sessions on one engine are the serve
posture. `NewSession` and `Query` are the one-conversation conveniences:
they build a dedicated engine whose release rides the session's Close (a
drained Query is already fully released). Zero in-repo importers existed,
so the rename was mechanical.

### What stays in the core closure

langchain fork (langgraph), OTel, zerolog, `internal/store` (database/sql),
the in-memory memoryStore — the engine proper.

## Implementation phases

1. Rename sdk→engine; add `WithChatModel` (+agentbuild plumbing).
2. Split settings (values/interface vs wocadb-backed store); agentbuild takes
   `settings.Source`; move openSettings/managed/OnSettingsReady to assembly;
   switch the six entry points to assembly.BuildAgent.
3. Split internal/memory/ladym out of internal/memory; add MemoryEngine/
   MemoryBuilder seams; RebuildMemory calls the builder.
4. Move openStorageBackends to assembly; add CheckpointSaver seam.
5. Acceptance.

## Acceptance

1. `go list -deps ./engine` contains none of: LadyM, modernc.org/sqlite,
   jackc/pgx, prometheus/client_golang.
2. A minimal host module importing only `github.com/projanvil/woca/engine`
   builds and runs one fake-provider Query turn (none posture, host tool).
3. Full repo `go test ./...` green; gofmt/go vet clean; entry-point behavior
   unchanged (flag surface and defaults identical).
4. English-only commits; research notes stay out of the repo.

## Risks

- `*settings.Store` has wide non-engine consumers (console, server, webd):
  they migrate to `settings/store` mechanically; the interface is only for
  the engine-side boundary.
- RebuildMemory semantics (live engine swap on settings change) must survive
  the builder inversion — covered by existing settings-reload tests.
- sdk_test fakes rely on the none posture already; the WithDB("none") calls
  become plain absence of a store.

## Partners: the official battery packs (2026-12-09)

The engine core stays interface-only; the official adaptations of third-party
technologies ship as sibling packages under `woca/partners/` — the
langchain-golang `partners/` convention (also OTel's sdk/etcd's contrib
problem, answered the LangChain way). A partner package is public, depends on
its technology, and is never imported by `engine` — hosts import the ones they
want and pay only those dependencies:

- `partners/sqlite` — `Saver(dir)` builds the durable sqlite checkpointer
  (one checkpoints.db inside dir, woca's typed serde). +5.9 MB binary.
- `partners/postgres` — `Saver(ctx, dsn)` builds the postgres checkpointer
  (its tables in the dedicated lgcp schema; Setup migrations applied).
- `partners/ladym` — `Engine(cfg)` and `Remote(cfg)` build the LadyM memory
  engines behind `engine.MemoryEngine`. +23.8 MB binary.

The woca binaries keep their behavior: the assembly layer now calls the
partners (one implementation, CLI and hosts on the same code). Acceptance:
`go list -deps ./engine` still excludes LadyM/sqlite/pgx/prometheus;
`go list -deps ./partners/sqlite` includes modernc.org/sqlite and nothing
LadyM; a host importing engine+partners/sqlite runs a real turn with a
durable checkpoint written.

## Module reversal (2026-12-09, second revision)

The single-module decision is reversed: the harness becomes an upstream
consumer of the engine, and the engine ships as its own Go module so a
host's `go get` never downloads the CLI/serve/web/deploy tree (the 13 MB
module zip, ~half of it files a host never touches) — the shape the
langchain-golang fork itself uses (core module + submodule version lines).

Layout:

- `engine/` is the root of module `github.com/projanvil/woca/engine`
  (tags `engine/vX.Y.Z`). The engine API stays the root package; the 40
  core packages of its import closure move from `internal/*` to public
  paths under the module (`engine/agent`, `engine/runner`,
  `engine/settings`, …, plus `engine/platform/executor|tenancy`) — the
  CLI needs them too, and public core packages are the langchain
  convention. Boundary fact: the moving set is closed (no reverse
  imports into the staying set).
- `partners/` is module `github.com/projanvil/woca/partners` (tags
  `partners/vX.Y.Z`), requiring engine — LadyM/sqlite/pgx stay out of
  engine by construction.
- The root module keeps the harness: cmd/*, assembly, server, consoles,
  web, deploy, ee — it requires `woca/engine` like any other host.
- A committed `go.work` covers the three modules for local development.
- Version pins: `engine/v0.1.0` and `partners/v0.1.0` tag the same commit
  as the root module's next release, which requires both at v0.1.0.

## Implementation notes (2026-12-08)

- `internal/cronexpr` was carved out of `internal/scheduled` (the parser the
  session-scoped cron tool needs; `scheduled` keeps the wocadb-backed durable
  service) — the agent core must not drag the DB backend through it.
- The agent core's CheckpointDir sqlite fallback is gone: a CheckpointDir
  without an injected saver now keeps the in-process MemorySaver; the
  assembly layer builds the durable saver from the same flag, so the CLI
  behavior is unchanged.
- Typed-nil trap: `opts.Options.Settings = st` with a nil `*store.Store`
  boxes a non-nil interface and bypasses the none-posture normalization —
  the assembly guards `st != nil` before assigning.
- `pluginListOrEmpty` gained a nil-Source guard (tests pass a nil interface,
  unlike the old typed-nil store).
- Tests moved with their subject: the default-assembly suites (build,
  storage, memory builder, BaseServerConfig) live in `internal/assembly`;
  the pure-core suites (connectMCP, claude MCP startup specs, browser
  opener, langfuse install, layers) stayed in `internal/agentbuild` with
  local helpers.
- The enterprise memory constraint moved into the assembly's LadyM builder
  (it governs the default implementation, not the core); servefront sets
  `assembly.Options.EnterpriseMemory` exactly where it set the old field.
