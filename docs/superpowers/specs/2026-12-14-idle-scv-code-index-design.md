# Idle SCV Code Index — Design

Date: 2026-12-14. Status: implemented (personal + EE console surfaces shipped;
the `scv` binary itself is an external native install — the driver reports
"scv not found" until one lands on the host).

## Problem

LadyM v0.11.0 stopped parsing code (memory only); code structure belongs to
SCV. woca sessions today start with zero codebase understanding: the first
question about "how does X work" pays the full discovery cost in-context.

## Goal

A settings-controlled background driver that, while a workspace is idle,
runs the SCV analyzer over the workspace and injects the generated
documents into the memory engine, so later sessions recall the codebase's
structure (architecture, summaries, file map) as memory. Personal edition
and enterprise edition share one code path.

Flow per workspace:

1. quiet window — every session of the workspace is not busy (in-process
   admission gate) and has no durable active run (`runstate.Ledger.ActiveRun`),
   sustained for `scv-idle-delay` minutes (per-workspace last-busy bookkeeping);
2. `scv run <workspace> --project <slug> --scv-home <home> --skip-unchanged`
   via the local executor (context timeout + process-group kill). SCV reads
   the workspace tree and writes only into the woca-managed SCV home
   (`~/.woca/scv` by default): `analysis/<project>/structure.vg` plus the four
   LLM documents (README, SUMMARY, ARCHITECTURE, FILE_INDEX) when a model is
   configured; without one the run still produces the graph and skips docs;
3. inject — forget this workspace's memories whose Source is `woca:scv`,
   then `Remember` each document (header + tags `scv,code-index`) and a
   one-line manifest into the live memory engine at the workspace scope.
   A `skipped` run (HEAD unchanged) re-injects nothing.

## Settings (engine/settings)

| Key | Row | Default | Meaning |
|---|---|---|---|
| `scv-idle-index` | `scv_idle_index` | false | master switch (live-read each tick) |
| `scv-idle-delay` | `scv_idle_delay` | 15 | quiet minutes before a workspace fires |
| `scv-bin` | `scv_bin` | "" | scv executable override (empty = autodetect: `$SCV_HOME/bin/scv`, `~/.scv-native/bin/scv`, PATH) |
| `scv-home` | `scv_home` | "" | SCV home override (empty = `~/.woca/scv`) |

Bool writes explicitly (false persists); empty strings and zero ints skip on
save (absence = default), mirroring `auto-wake`. All four are live-read by the
driver — no restart, no rebuild effects.

## Driver

`internal/server/scvidx.go` — `scvIdleDriver`, started next to
`startScheduledLoop` at `ServeStarted`, one ticker (30s) per deployment:

- `settings.Load()` per tick; off clears bookkeeping.
- Workspace set = server workdir ∪ alive sessions' workspaces (deduped).
- Busy = any session of the workspace inside the admission gate or holding a
  durable active run; busy stamps `lastBusy[ws]`. First sighting also stamps
  (a workspace must stay quiet one full window before its first index).
- Single-flight per workspace; after a finished run the workspace re-enters
  the quiet window (re-runs are gated by SCV's own `--skip-unchanged`).
- Model credentials come from the settings store (provider/model/base-url +
  the matching secret); the key reaches the child via `--api-key-env`
  (never argv). No model ⇒ structure-only run, logged.
- Injection goes through `memEngineLive()` (hot-rebuild tracked). The
  workspace string is the session vocabulary verbatim; on the remote engine
  the tenancy context of the workspace's most recent session keys the
  memory scope — no hand-built keys.

## Non-goals

- No sandbox path: SCV is read-only on the workspace and writes only to the
  woca-owned SCV home; the EE queue/worker dispatch is not used.
- No new tools: `scv_*` host tools (partners/scv) are a separate surface.
- No per-workspace settings overrides (global switch only).

## Security

- The API key crosses to the child through an environment variable only.
- `--scv-home` lives under `~/.woca`; SCV never receives a write path into
  the workspace. Documents are read back with a size cap (128 KiB each).
- Injection content is data, not instructions: it enters the memory store
  exactly as user memories do (same gate, same recall path).

## Surfaces

- Web settings: new "Code index" section (switch, delay, binary, home,
  read-only last-run status from the settings payload's `scv_index` field).
- TUI/`woca config`: free via the generic key tables.
- EE: the four keys join the configsvc payload and the bridge overlay
  (`applyManaged` set table + store overlay/lock tables), so an enterprise
  console can pin them; the configsvc-web settings form gains the fields.
  The bool overlay is one-way like every overlay bool (pin on, never force
  off) — configsvc rides each key only when the operator's raw row pins
  it, the same signal the subagent cap uses.

## Implementation notes (2026-12-14)

- `internal/scvidx`: `Locate`/`Slug`/`DefaultScvHome`/`Run`/`Inject`.
  The child runs through `Executor.Start` (not `Exec`): SCV spawns a
  subprocess tree, and only the started-process path terminates the whole
  group on timeout — an Exec timeout would orphan SCV's children holding
  the output pipes (caught by the timeout test taking 30s instead of
  100ms).
- The driver (`internal/server/scvidx.go`) stamps `lastBusy` on the first
  quiet sighting, so a workspace always owes one full window before its
  first index; a finished run re-arms the window. Busy = admission gate ∨
  durable active run ∨ durable session state (`running`/`awaiting`).
- Injection tenancy reuses the wake driver's derivation
  (`Ledger.SessionTenant` over the workspace's most recent session);
  personal deployments stay tenantless and the embedded engine scopes by
  the plain workspace string.

## Test plan

- settings roundtrip (on/off persistence, delay normalize, paths).
- `internal/scvidx`: Locate; Run against a fake `scv` script (done/skipped/
  failure/timeout, NDJSON parsing); Inject against `memory.InMemory`
  (purge-old + remember-new + skip-on-skipped).
- Driver pure logic (quiet-window bookkeeping) with a fake clock.
- configsvc payload/patches coverage for the new managed keys.
