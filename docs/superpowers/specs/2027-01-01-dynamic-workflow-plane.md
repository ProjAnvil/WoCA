# Dynamic Workflow Plane — Design Spec

Date: 2027-01-01. Branch: `feature/dynamic-workflow`. Status: P0
implemented (this document describes what shipped and what is deferred).
Research basis: `woca-internal-docs/dynamic-workflow-research-2026-12-30.md`
plus the conversation design round (Design B — declarative graph, harness-APP
mounting).

## 1. What this is

A dynamic workflow is a model-authored **declarative graph** of subagent
tasks, deterministic command gates, and a final report, executed by the
harness without spending the main conversation's context. The model
submits one graph through the `WorkflowRun` tool; the harness validates it
whole, runs it to settlement (parallel tasks, fan-outs over data-decided
lists, bounded loops, conditional branches), journals settled work, and
returns the report as the tool result.

Vocabulary derives from the engine's own: a unit of subagent work is a
**task** (the Task tool's word), an agent name is a **conversation**
reused across tasks (same name — same thread, persona frozen at first
use). The orchestration object is a **graph**.

## 2. Mounting decision (and its boundary)

The whole feature plane lives in the harness APP layer
(`internal/workflow` + assembly wiring). The engine is "almost" untouched;
the three engine-side additions, each additive:

1. **Settings vocabulary** (`engine/settings`): `workflows.enabled`,
   `workflows.max-agents`, `workflows.queue-depth`,
   `models.max-concurrent`, `subagents.over-cap` — the settings package is
   the repo's single source of config truth; adding keys there instead of
   a workflow-local store honors the no-second-source ruling (WoCA#6).
2. **Subagent over-cap mode** (`engine/agent`): `subagents.over-cap =
   reject|queue` (default `reject`, preserving D12). Queue mode moves the
   fan-out gate from the decision pass to the child node: children hold at
   `subagentRuns.waitForSlot` (close-and-replace signal from
   `finish`/`stopSession`; ctx-aware) — the batch still dispatches, so no
   self-deadlock.
3. **Origin attribution seam** (`engine`): `agent.WithCallOrigin` (the
   child node's carrier pair, exported) + `agent.CallIDFrom` +
   `Engine.BindSession(SessionOrigin)` (for embedders; the serve path uses
   the agent-level seam directly) + `App.Exec` exposure.

Rationale: the engine is embedded by three sibling projects; workflow is
a harness product feature only woca consumes. APP-layer seams used as-is:
`opts.ExtraTools` (main agent's toolset only — subagents cannot nest),
`opts.Middlewares` (the model gate), `agent.Invoke(ctx, history, threadID)`
(derived conversations), the process executor (`App.Exec`, the Bash
tool's backend), and the settings store.

## 3. The graph contract

Nodes (unique ids; ≤64 nodes / ≤128 edges, refused whole over the caps):

- `task` — one derived agent conversation: `{agent: {name, persona},
  prompt, schema}`. Prompt and agent name template `{{item}}` on fan-out;
  `schema` validates the answer's fields (string|number|boolean|enum|array);
  answers decode from (optionally fenced) JSON objects.
- `command` — a deterministic gate the harness itself runs:
  `{cmd, args, timeout_ms}`; fixed argv, never a shell; exit codes are
  values the graph branches on. The literal command set ships in the tool
  description/confirmation surface.
- `report` — the final handoff, `{{node}}` / `{{node.field}}` templated
  from prior results. At most one, always a sink.

Edges:

- `seq` (default) — the target runs once the source settles.
- `fan` — `{over: "<field>"}`: one target instance per item of the
  source's structured result list; `{{item}}` binds per instance; the fan
  edge is the target's only incoming edge; the aggregate preserves item
  order. Fan-out count is data-decided — the model declares the
  *dimension*, the data decides the *count*.
- `cond` — `{when: {path, op, value}}` (ops: eq ne in exists gte lte
  empty): the target runs when the predicate holds on the source's
  result. A cond edge pointing backwards is a **bounded loop**:
  `max_rounds` required; forward delivery lands only on the loop's final
  round.

Validation refuses whole (never trims): duplicate ids, unknown types, fan
over non-task results, fan targets with extra inputs, multiple reports,
persona drift on one agent name, unbounded cycles, malformed predicates,
size caps.

## 4. Execution semantics

- Ready-set scheduler: an instance runs when every non-loop incoming edge
  is settled-with-delivery; a back edge is a re-entry signal, never a
  wait. Skips cascade (all inputs settled, none delivered).
- Concurrency: `workflows.max-agents` concurrent instances; over-cap
  instances queue FIFO; a pending queue deeper than
  `workflows.queue-depth` fails the run (`ErrQueueDepth` — no silent
  trim).
- Tasks run as derived conversations: `agent.WithCallOrigin(ctx, callID,
  runID)` attribution (undo, command ledger, tenant propagation group
  under the spawning run), thread `wf-<run>-<agent>` (checkpoint
  continuity: the same agent name keeps its conversation), persona as the
  frozen system message.
- Commands run through the assembled process executor (local or sandbox —
  the Bash tool's backend), workdir = the app's workdir.
- Journal: `workflow_journal` (wocadb, sqlite + pg + tenant loop) keys
  settled tasks/commands by instance identity + rendered prompt; a
  resumed or amended run replays byte-identical work at zero cost.

## 5. Configuration

| key | default | effect class |
|---|---|---|
| `workflows.enabled` | true | restart (assembly gate, apps-enabled shape) |
| `workflows.max-agents` | 8 (1–64) | live (read per run) |
| `workflows.queue-depth` | 256 (1–4096) | live (read per run) |
| `models.max-concurrent` | 0 = unlimited (0–128) | restart (middleware freezes at assembly) |
| `subagents.over-cap` | reject | restart (agent assembly) |

Model-call concurrency and subagent concurrency are deliberately separate
keys: they bound different resources (in-flight API requests vs live
agent contexts); over-cap **model calls always queue** (the ModelGate
semaphore middleware), while over-cap foreground Tasks reject or queue
per the over-cap key. All five keys ride settingsapi (with
restart-class flags) and the CLI settings surface.

## 6. Completion state (2027-01-01, second batch)

The P1 backlog shipped (engine v0.5.6 + the root completion batch):

- **Confirmation surface**: WorkflowRun sits in the shell class
  explicitly, so the default posture asks before every run — the graph
  JSON and its literal command set ride the approval card's structured
  args (the whole HITL roundtrip, no new mechanism).
- **Authoring skill**: woca-plugins/skills/workflows (the graph
  vocabulary, sizing, failure/retry semantics), gated with the tool on
  workflows.enabled.
- **/workflow slash command**: shared table entry + the console command
  (Result.Prompt, the /init shape) + the web run-creation intercept, all
  funneling into workflow.ObjectivePrompt's binding trigger.
- **Web settings section**: the Workflows section (five keys, effect
  classes in the copy, managed-overlay lock) + store/types/i18n/tests.
- **EE per-tenant scoping**: the five keys ride the configsvc pack (pin
  list, kv export, payloads) beside the apps-enabled pinned-bool
  precedent.

Deliberately not built (recorded decisions, not gaps):

- **Amend/Resume explicit tools**: the Claude Code shape (relaunching
  the same graph in the session replays settled nodes from the journal)
  is the shipped semantics; the ZCode-style explicit tool face stays
  un-built until a need outgrows it.
- **Background execution with completion notification**: the run
  executes synchronously in-turn (a valid execution posture); moving it
  onto the background-task plane is future work of its own.

### 6.1 The workflow run card (shipped)

The run's live observation surface — the ZCode chat-card shape, mounted
on the AppCard idiom: the runner emits lifecycle events
(`Options.OnEvent`), the tool folds them into per-session snapshots
(`workflow.ActiveStatuses`, scoped by `tracing.RunFrom`), and
`GET /api/sessions/{id}/workflow` serves them to `WorkflowCard.vue`,
which polls while its tool call is in flight and renders the node list
with per-node states plus the settled report (reload parity from the
persisted result). A failed call falls through to the generic tool card,
same posture as the app card. No SSE contract change.

## 7. Test inventory

Engine: settings key chains (valid/invalid/fixture), queue-mode registry
tests + `TestSubgraphCapQueues` e2e (cap+1 children all run to done),
`TestBindSessionOrigin`, `TestWithCallOrigin`. Workflow package (17
tests, `-race` clean): validation, linear chain, fan-out with `{{item}}`
naming, cond branch, 3-round bounded loop, MaxAgents barrier, queue-depth
refusal, journal resume, schema refusal, non-list fan failure, predicate
ops, command replay, adapter threads/persona/JSON decode, ModelGate
cap+cancel, DBJournal round-trip, tool end-to-end. Server:
`TestSettingsWorkflowKeysPatch` (live vs restart classes, enum refusal).
