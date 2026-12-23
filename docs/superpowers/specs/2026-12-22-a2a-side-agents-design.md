# A2A Side Agents (workspace-scoped agent interop) — Design Spec

Date: 2026-12-22 · Status: implemented (after Batches A–D, a layering revision was ruled by the user on 2026-12-23 — see "§7 Final layering revision"; the original design text below is kept as the audit trail) · Baseline: main @ 7598742a

Origin: user-initiated. The original pain: cross-project agent collaboration today detours through GitHub issue channels; the ask is for woca to implement A2A (proposed by Google, hosted by AAIF, v1.0 stable 2026-03) so that every workspace carries a discoverable, delegatable side agent; a session created by a delegation must appear in its owning workspace's drawer with an A2A marker; the personal and EE editions assemble the same semantics. A first A2A research-and-design pass happened on 2026-12-15 (the old draft concluded: two flat engine Options slots + BuildAgent ConnectA2A); this spec is a **revision** per the user's 2026-12-22 ruling: the engine provides only the semantics and the a2a-go package introduction, with the concrete implementation living in the host (app) layer.

## 0. Overview and non-goals

**What we build**:

1. New package `engine/a2a`: the task↔Session semantics translation layer + a thin a2a-go SDK wrapper (no SDK types leak onto the engine's public face) + the gRPC zero-link defense.
2. Host assembly face (personal edition): the `internal/a2a` side — a workspace side-agent registry (wocadb-backed), an in-process executor, `a2aSlot` assembly (following the scheduledSlot precedent), and injection of the delegate/list_agents/get_agent_card tools.
3. Persistence and visibility for A2A-created sessions: a `sessionMeta.origin` field, a preset title, the `session_created` SSE event, a drawer badge, i18n.
4. The wire face (free with the personal edition): a loopback A2A JSON-RPC server, so any local third-party A2A client (ANet node, Codex, ZCode, …) can call this machine's side agents directly.
5. EE assembly (Batch E): the registry lands in PG+RLS, presence rides the bridge heartbeat, the executor becomes wire-over-tunnel, the bridge gains a `/a2a` forwarding route, and permissions.Rules governs cross-machine delegation.

**Non-goals**:

- gRPC/REST bindings — v1 is JSON-RPC+SSE only (measured grpc link cost +8.9 MB, see §4; on the SDK side a2agrpc/a2apb are separate packages, zero link cost unless imported).
- A2A push notifications (webhooks) — untenable behind NAT; the EE topology falls back to tunnel event delivery; the protocol methods `tasks/pushNotificationConfig/*` are not implemented.
- ListTasks/task polling/`tasks/resubscribe` — trimmed from v1; delegation is the blocking+stream pair of states.
- ANP's DID/KERI identity, x402 payment — over-engineered for single-tenant personal/enterprise deployments; identity goes through the existing authcore / local process boundary.
- Remote side agents joining Agent Teams formations (team.go semantics are same-graph teammates; a cross-A2A peer is a foreign-graph equal) — later phase.
- A UI configuration/admin surface for side agents — Batch C delivers only marking and visibility; configuration rides assembly defaults.
- Agent↔agent automated negotiation/orchestration — the registry is a catalog, not a switchboard; delegation decisions stay with the calling agent.

## 1. Verified baseline facts (file:line @ baseline)

### Engine side

- `Options` struct `engine/options.go:29-116`; the existing external-service slot precedents are `MCPServerSpecs []agentbuild.MCPServerSpec` (options.go:101, the structured MCP list) and the legacy `MCPServers []string` (options.go:58).
- `MCPServerSpec` is defined at `engine/agentbuild/mcpspec.go:37-57` (Name/Transport/Command/URL/Headers/Optional/ConnectTimeout); the structured connection path `ConnectMCPStructured` (mcpspec.go:87, one dial goroutine per spec, in parallel) is called inside `BuildAgent` at `agentbuild/build.go:235`, producing extraTools (:437).
- Tool naming prefix precedent `engine/mcp/tool.go:28-29`: `mcp__%s__%s` (server, tool).
- Session face: `Engine.Session`/`NewSession` (engine.go:113/192); `ThreadID` rehydration engine.go:122-124 (`e.opts.ThreadID != "" → s.sessionID = e.opts.ThreadID`); the runner pins `WithThreadID(s.sessionID)` every turn (engine.go:414, runner/runner.go:90). **engine.Session carries no metadata/attributes map field** (Session struct engine.go:158-186).
- Interrupts/cancel: `WithDeferredInterrupts` (options.go:245), `EventInterrupt` (event.go:31), `Resume` (engine.go:636), `ResumeFromCheckpoint` (rehydrate.go:86), `PendingInterrupts` (rehydrate.go:40), `CancelTurn` (engine.go:281); the interrupt type family at `engine/interrupt.go:15-88` (AskUserInterrupt/ApprovalsInterrupt etc., `CardAnswer` :81).
- `EventSink.Emit(typ, data)` (eventsink.go:20-22); the retained-event type table eventsink.go:57-60.
- The `machinetag` package `engine/machinetag/machinetag.go`: producer tags (:27-40, ScheduledTask/QueuedUserInput/StopHook/TaskFork/RelevantMemory) + the `Prefixes` exclusion family (:47-53).
- The HostTool injection face: `ToolDecl{…layer, host bool}` (spec.go:35-48), `HostTool(t, cat)` (spec.go:84-86), compiled into `agentbuild.ToolPlan` (agentbuild/toolplan.go:18-42).
- engine/go.mod: `module github.com/projanvil/woca/engine`, `go 1.26.4`; **go.sum carries zero grpc/protobuf/genproto entries** (verified by grep).

### Host side (the woca main module)

- The assembly seam: `internal/assembly/build.go:23-40` (Options composition) + `assembly.BuildAgent` (build.go:59-79).
- **The slot-injection precedent**: `internal/servefront/serve.go:548-549` — `scheduledSlot := &scheduled.Slot{}; opts.ExtraTools = append(opts.ExtraTools, scheduled.TaskTools(scheduledSlot)...)`, then assembly.BuildAgent (serve.go:550). A2A is fully isomorphic.
- The wake/trigger chain (delegated tasks reuse this path): `fireScheduled` → `s.agent.QueueNotificationFor(t.SessionID, "scheduled-task", …)` (internal/server/scheduled.go:53-67) → the wake driver starts a run with `runOptions{auto: true, trigger: items[0].Tag}` (wake.go:128) → the `run_started` SSE event carries auto/trigger annotations (internal/server/runs.go:656-662).
- Session persistence: `handleCreateSession` (internal/server/sessions.go:36-87) — mints `newSessionID()`, writes the empty transcript `save(ctx, id, nil, ws)`, `recordMeta(sessionMeta{…})` (:73-78); the comment at :63-72 states the index is the existence oracle for scheduled tasks and the sidebar.
- `sessionMeta` (internal/server/session.go:214-228): ID/Workspace/WorkspaceName/WorkspaceID(EE)/UpdatedAt/`Title omitempty`/MessageCount omitempty — **no origin/labels fields**; the listing JSON `sessionSummary` (session.go:399-410, carries run_status/run_id).
- Titles: `sessionTitle(msgs)` (session.go:596-603) = the first non-empty RoleHuman content truncated to 40 runes; `titleAfterSave` (:608-613) does not overwrite an existing Title. **No system-prefix convention exists**.
- Notification tag wrapping: `engine/agent/queue/queue.go:57-63` `<tag>\n…\n</tag>` (tags: scheduled-task/background-task-completed/queued-user-input); the web side `NOTICE_TAGS` (web/src/lib/transcript.ts:19) recognizes them as notice cards.
- SSE event vocabulary: `internal/server/ssevents.go:10-29` — **no session_created**; the drawer list boots with one fetch (web/src/stores/sessions.ts:244-272 init), and SSE handles only session_state/wake_capped/activity_changed (stream.ts:118-149).
- Frontend drawer: `web/src/components/Sidebar.vue:303` mounts `SessionList`; **`web/src/components/SessionList.vue:142-180`** is the row rendering (session-row, :146 active/awaiting; icons :155-167 status-conditional only; title :168; time :169); grouping via `workspaceGroups` (stores/sessions.ts:179-195). **No badge precedent on rows**; badge precedents: `web/src/components/activity/OriginBadge.vue` (brand-soft pill), ChatPanel.vue:190-195 the "Auto" pill (`store.runAuto[activeId]` → `t('chat.autoRun')`).
- Client types: `web/src/types.ts:3-13` (Session), :238-249 (SessionSummary) — neither has origin.
- i18n: `web/src/i18n/locales/{en,zh-CN}/sidebar.ts` (the sessions.* namespace; `sessions.newSession` :9); badge copy precedent `chat.autoRun` (en/chat.ts:59 'Auto' / zh-CN/chat.ts:59 'Auto'); new domains follow the index.ts module convention.
- Agent Teams (reference, not reused): `engine/agent/team.go:18-19` (a teammate = a persistent named session on the same graph), `maxActiveTeammates=8` (:40), surfaced via the `/agents` slash command (internal/slashcmds/slashcmds.go:41).
- The activity panel (where delegation entries land): `web/src/components/activity/ActivityPanel.vue:27-32` four tabs (todo/background/subagents/scheduled) + the Snapshot API `GET /api/sessions/{id}/activity` (server.go:506).

### Measured dependencies (2026-12-22, a2a-go v2.9.0, minimal binary `-ldflags="-s -w"`)

| Variant | Size | grpc linked |
| --- | --- | --- |
| `a2a` only (protocol types) | 2.1 MB | none |
| `a2asrv`+`a2aclient` (full JSON-RPC) | 3.7 MB | **zero bytes** |
| + `a2agrpc/v1` | 12.6 MB | grpc v1.83.2 |
| Reference: minimal binary importing today's engine | 19.2 MB | — |

`a2agrpc`/`a2apb` are separate packages (verified by grep: grpc/protobuf are imported only by them); the JSON-RPC path adds 974 bytes to go.sum with zero grpc transitive dependencies. The SDK's go.mod hard-requires grpc — the require entries land in our go.mod/go.sum, **but nothing links**.

## 2. The layering ruling (user, 2026-12-22)

| Layer | Responsibility | Vehicle |
| --- | --- | --- |
| **engine** | Semantics + the a2a-go package introduction: task↔Session state translation, the contextId↔ThreadID mapping, the interrupt/resume/cancel translation table, owned protocol vocabulary types (A2ARemoteSpec/TaskState etc.), thin wrappers over the SDK client/server constructors; **zero SDK type leakage** | new package `engine/a2a` |
| **Host (personal)** | The implementation: the side-agent registry (wocadb), the inproc executor, a2aSlot assembly, the delegate tool family, the loopback A2A server, session persistence (the origin writer) | `internal/a2a` + assembly in `internal/servefront` |
| **Host (EE)** | The same engine semantics, different assembly: the registry in PG+RLS, presence over the bridge heartbeat, executor=wire-over-tunnel, the bridge `/a2a` forwarding route, permissions.Rules governance | `ee/` + the bridge face |
| **Frontend** | The drawer A2A badge, activity-panel delegation entries, i18n — the same components in both editions, rendering data fields with zero edition branches | `web/src` |

Difference from the 2026-12-15 draft: the old "two flat Options slots + ConnectA2A inside BuildAgent" becomes **host-side slot injection** (isomorphic to scheduledSlot, the serve.go:548 precedent). Reasons: ① the user ruled the implementation belongs to the host; ② the agent-level carried semantics are not weakened — host assembly *is* the declaration, while an Options slot is a connection action internalized into the engine, against this layering; ③ other engine embedders (Sentia/Corpit/kbcli) assemble for themselves as needed; the engine does not make connection decisions for them.

**One semantics for both editions**: the forking is contained at the assembly seam (the standing principle), zero runtime form-sniffing; zero frontend branches.

## 3. Design

### D1 The `engine/a2a` semantics package

New package `engine/a2a` (inside the module, zero new go.mod dependency surface: only the `a2a`/`a2asrv`/`a2aclient` packages of a2a-go/v2). Four file faces:

1. **Vocabulary types** (owned, mirroring the MCPServerSpec style):
   - `A2ARemoteSpec{Name, CardURL, Optional, ConnectTimeout, Auth}` — describes one remote A2A agent (the inbound face's resolution target).
   - `TaskState` (submitted/working/input-required/completed/failed/canceled/rejected) — **owned constants**; the conversion functions to the SDK enums stay private to the package.
   - `Task{ID, ContextID, State, StatusMessage string, Artifacts []Artifact, Caller string}` — the in-process delegation return value (inproc and wire share the shape).
   - `AgentCard{Name, Description, Skills []Skill, URL, Streaming bool}` — the shared catalog/discovery vocabulary.
2. **The translation layer** (pure functions, the single source of truth for task↔Session semantics):
   - `ContextIDToThreadID(contextID) = "a2a-" + contextID` (the contextId pins the session, the same path as the engine.go:122-124 rehydration; the prefix isolates it from the user-typed ThreadID space).
   - The state translation table: A2A `input-required` ↔ engine suspended (non-empty `PendingInterrupts`), `canceled` ↔ `CancelTurn`, `working` ↔ run in flight, `completed/failed` ↔ run terminal. Both directions, one function each.
   - `InterruptToInputRequired(Interrupt) → (Task, the CardAnswer face awaiting answers)`: AskUserInterrupt/ApprovalsInterrupt → A2A `input-required` + a status-message digest; the reverse `AnswerFromA2A(payload) → []CardAnswer`.
3. **SDK wrappers** (thin constructors; SDK types stay behind the package):
   - `NewJSONRPCServer(card AgentCard, exec Executor, log zerolog.Logger) (http.Handler, error)` — wraps the a2asrv handler construction + AgentCard resolution.
   - `Dial(ctx, spec A2ARemoteSpec) (*RemoteAgent, error)` — fetches the card, checks protocolVersion, builds the client; `RemoteAgent.Send(ctx, msg) (Task, error)` (blocking) + `Stream(ctx, msg) (<-chan TaskEvent, error)` (SSE).
   - The `Executor` interface (**the core seam**): `Handle(ctx, req TaskRequest) (TaskStream, error)` — implemented by both inproc (host) and wire (server side); engine/a2a only defines the interface + the state-machine wrapper, never the business logic.
4. **The dependency defense** (see §4): an in-package test asserting the import set.

The engine's public face grows only the §3.D1-1 owned types + the `Executor` interface + the two constructors; `Options` is untouched (the layering ruling).

### D2 Host assembly (personal edition): registry + inproc executor + a2aSlot

New directory `internal/a2a/`:

1. **Registry** (`registry.go`): key = workspace path, value = `Registration{Workspace, WorkspaceName, AgentName, Skills []Skill, State (idle/busy), LastSeen}`. Persistence lands in the new wocadb table `a2a_agents` (the schema follows the standing wocadb migration convention); an in-memory index + startup load. Registration timing: batch-register the known workspaces at serve startup + incrementally as workspaces appear/disappear (assembly-layer hooks). The capability declaration (Skills) derives from the workspace profile: a CLAUDE.md digest + explicit declaration fields (explicit in v1, no automatic tool enumeration — the opacity principle).
2. **InprocExecutor** (`inproc.go`): implements `engine/a2a.Executor`. The `Handle` flow:
   a. Resolve/create the target workspace's side session by `req.ContextID` (see D4; `ContextIDToThreadID` pins the ThreadID).
   b. Assemble the delegation notification message (the `<a2a-task caller="…">…</a2a-task>` wrapper, new machinetag vocabulary, see D4).
   c. Enqueue through the wake chain: `QueueNotificationFor(sessionID, "a2a-task", …)` — **the full scheduled wake machinery is reused** (queue coalescing, the lease's single worker, persist-then-ACK), the run starts with `runOptions{auto: true, trigger: "a2a:" + caller}` (mirroring wake.go:128).
   d. Status backfill: subscribe to that session's events (the session_state SSE face), translate them to TaskState; blocking semantics = wait to terminal state or timeout, stream semantics = incremental relay.
   e. Suspension propagation: a non-empty `PendingInterrupts` on the target session → the Task goes input-required; the delegator receives it and translates it into an ask_user interrupt **in its own session** (the calling agent decides how to answer or escalate to its user).
   f. A concurrent second send = rejected (mirroring the 12-15 ruling: with a live run on the same contextID, return a busy Task with ErrAskInProgress semantics).
3. **Slot** (`slot.go`): `type Slot struct{ Registry; Exec; Log }`; at assembly, `a2a.DelegateTools(slot) []coretools.Tool` produces the tool family (see D3); one line at the assembly site: `a2aSlot := a2a.NewSlot(...); opts.ExtraTools = append(opts.ExtraTools, a2a.DelegateTools(a2aSlot)...)` (isomorphic to serve.go:548).
4. **The loopback wire face** (`server.go`, Batch D): `engine/a2a.NewJSONRPCServer(card, slot.Exec, log)` yields the handler; the personal edition mounts it on `127.0.0.1` with a random port (the port + token land in a `~/.woca/` runtime file), the AgentCard at `/.well-known/agent-card.json`. Any local A2A client can discover and call this machine's side agents; the `delegate` tool's target resolution gains "the local loopback card" as a reachable peer (later phase; read-only first).

### D3 The tool face: delegate / list_agents / get_agent_card

Host-injected (ExtraTools), carried by default by **both** the main agent and side agents of every workspace (toggleable via ToolPlan Use/Omit):

- `list_agents(query)` → an `[]AgentCard` digest (reads the registry; the query matches locally, never leaves the process).
- `get_agent_card(name)` → one card's detail (skills/description/online state).
- `delegate(target, message, opts…)` → `(Task, error)`: target resolution (registry hit → inproc; miss + a configured remote `A2ARemoteSpec` → `Dial` over the wire) — **the resolution fork is contained inside this one tool implementation**, zero branches on the agent side. Returns the Task state machine; with `wait=true` blocks to a terminal state.
- The tools take no `a2a__` prefix (they are first-class host-injected tools, not proxies of remote tools; the `a2a__` prefix is reserved for a future wire-remote tool passthrough, mirroring mcp/tool.go:28-29).
- Governance: every delegate call passes the existing permissions face (tool-level allow/deny); on the EE side Batch E adds cross-workspace/cross-machine rules through permissions.Rules. **This is the governance layer A2A the protocol does not own — woca's differentiator**.

### D4 Persistence and visibility of A2A-created sessions (backend)

**The ruling (on the user's question "expose a side-agent session-creation API vs hardcode": neither)**:

- No new public API: the executor creates sessions through the same path as `handleCreateSession` (the internalized function of sessions.go:36-87 — extract `createSessionIn(ctx, ws, opts)` shared by the HTTP handler and the executor, **not a new power face**, a second caller of the existing path).
- No hardcoded if-else: the provenance mark is a data field, and the executor is its only writer.

Implementation:

1. `sessionMeta` gains `Origin string` (`omitempty`; session.go:214-228). Values: empty = user; `a2a` = an A2A delegation. Passed through by `sessionSummary` (session.go:399-410); the frontend `Session`/`SessionSummary` types gain `origin` (types.ts:3-13/238-249).
2. `createSessionIn` gains optional `origin`/`title`: at executor creation time preset `Title = truncate(caller + ": " + delegation digest, 40)` (the title-after-save rule that a non-empty Title wins, :608-613, guarantees it is never overwritten later). The title carries the provenance, so the session is recognizable even if the badge is not rendered.
3. New machinetag producer tag: `A2ATask = "<a2a-task"` (the machinetag.go:27-40 family) — the delegation notification enters the transcript wrapped as `<a2a-task caller="…">…</a2a-task>`; the engine-side `Prefixes` exclusion family, `ci/check-machinetag-contract.sh`, and the web `MACHINE_TAG_PREFIXES` (cross-checked against transcript.ts NOTICE_TAGS) extend together — **the consumption-side exclusions follow automatically** (retain.go and the TUI folding logic read the Prefixes table).
4. The `run_started` event already has the auto/trigger annotation face (runs.go:656-662); `trigger="a2a:<caller>"` rides it for free; the ChatPanel "Auto" pill semantics extend unchanged (no new vocabulary).
5. **New SSE event `session_created`** (extending the ssevents.go:10-29 vocabulary): broadcast by the executor after persisting a new session; the frontend stream handler (stream.ts:118-149) calls `store.insertSession()` on receipt (the init one-shot fetch stays; the increment rides the event) — guaranteeing **the session always shows up in the drawer with no manual refresh**.

### D5 Frontend

1. **The drawer badge** (SessionList.vue:142-180): inside the session-row, after the icon and before the title, render a brand-soft pill when `s.origin === 'a2a'` (styling per the OriginBadge.vue precedent; the palette stays with the black-white-grey theme). Data-driven, zero edition branches.
2. i18n: `sidebar.a2aBadge` (en: 'A2A' / zh-CN: 'A2A'; minimal copy — the badge is the semantics) + `sessions.a2aSessionTitle` if needed (the title is preset; not added for now).
3. **The activity panel**: the four ActivityPanel tabs are untouched; an in-flight delegation rides the existing run event stream as trigger=`a2a:*`, no new tab (v1; revisit for density in a later phase).
4. Opening an A2A session's chat view: the normal session view; the leading `<a2a-task>` notification renders as a notice card per NOTICE_TAGS (automatic once transcript.ts:19 is extended; zero new components).

### D6 The loopback wire server (personal-edition interop, Batch D)

See D2-4. Key points: the AgentCard skills = the registry's explicit declarations; an external `message/send` reaching the `Executor` goes through the same Handle path as inproc (single semantics source); authentication = a local token (loopback-only by default, never leaves the machine); `input-required` returns to external clients verbatim per the A2A protocol (external clients answer themselves), coexisting with inproc's local translation — **the executor never forks semantics by caller identity, it only returns the shape each face (wire/inproc) expects per protocol**, with the difference contained in the translation layer's two exit functions inside engine/a2a.

### D7 EE assembly (Batch E, phased)

1. **Registry on PG + RLS**: the same `internal/a2a.Registry` interface; the EE implementation lands in wocadb PG, tenant isolation per the standing RLS convention; the presence field LastSeen is refreshed by the bridge heartbeat (the nacosrt registration + heartbeat precedent).
2. **The bridge `/a2a` forwarding route**: the bridge is already an HTTP relay; a new path segment forwards edge-inbound A2A JSON-RPC to the in-process loopback handler (D6's handler mounted inside the bridge process) — the tunnel model is unchanged, zero new machine-side inbound ports.
3. **executor = wire-over-tunnel**: when the delegate target resolves to a remote machine, `Dial`'s CardURL points at the edge's public face; the edge reaches the target bridge's `/a2a` over the tunnel; an offline target → the delegation lands in a durable inbox (a wocadb table, persist-then-ACK; the target's bridge pulls and wakes on connect).
4. **Governance**: permissions.Rules gains the cross-workspace/cross-machine delegate rule face (the rule vocabulary joins the existing Rules system, nothing parallel is built); auditing rides the existing ops face.
5. **Unchanged**: the engine/a2a semantics package, the frontend, and the session-visibility chain — all three are untouched in EE or differ only in assembly.

## 4. Dependency and size defenses

1. Import only the `a2a`/`a2asrv`/`a2aclient` packages; **importing `a2agrpc/*`, `a2apb/*`, `a2acompat/*` is forbidden**.
2. The defense test (`engine/a2a/imports_test.go`): walks the package import graph and asserts no `google.golang.org/grpc` or `google.golang.org/protobuf` prefixes — a vocabulary-face regression test per the gateway boundary audit precedent.
3. The binary growth budget: full JSON-RPC is 3.7 MB bare; the engine already carries the net/http base, so the expected net growth is ≤1.5 MB; a CI or local `go build` size comparison is recorded in the PR description, not a gate.
4. grpc require entries appearing in go.mod (the SDK's hard declaration) — accepted, not linked; no require-pruning attempts (the module graph is the SDK's sovereignty).
5. The SDK is pinned at v2.9.0; upgrades follow the dependency-upgrade round convention, running the imports defense first.

## 5. Batch plan

| Batch | Contents | Acceptance |
| --- | --- | --- |
| **A** | The `engine/a2a` semantics package: vocabulary types, the translation layer, the Executor interface, the SDK wrapper constructors, the imports defense test; engine go.mod gains a2a-go/v2 | Package tests green; the defense test proves zero grpc linking (a `go list -deps` assertion); the public-face godoc shows no SDK types |
| **B** | Personal-edition host: `internal/a2a` (registry/wocadb table/inproc executor/slot/tool family) + the `createSessionIn` extraction + the origin field + machinetag A2ATask + the wake-chain trigger | Same-machine two-workspace e2e: workspace A's main agent `delegate` → B's side session persists, the run starts, the terminal state returns; origin lands in the store |
| **C** | Frontend: the session_created SSE, the drawer badge, i18n, notice-card rendering | Playwright: when a delegation happens the drawer shows the badged session instantly; survives reload; en/zh copy |
| **D** | The loopback wire server + AgentCard + local token | A local A2A client (an e2e written with the a2a-go client) discovers via the card and completes message/send; an input-required round trip |
| **E** (EE) | Registry PG+RLS, presence, bridge `/a2a`, wire-over-tunnel, the offline inbox, the permissions.Rules face | A two-machine EE compose simulation: cross-machine delegation, offline catch-up delivery, the governance rejection path |

Dependency order: A→B→C serial; D depends on A; E depends on A+B. B/C can run in parallel with D.

## 6. Rulings and open questions

**Ruled**:

1. engine = semantics + the SDK introduction; the implementation belongs to the host (user, 2026-12-22; revising the 12-15 draft's two-Options-slots + BuildAgent ConnectA2A plan).
2. No public side-agent session-creation API and no hardcoding: the existing creation path is internalized and shared + the `sessionMeta.Origin` field, the executor its only writer (the user's question; this spec's answer).
3. The badge = data-driven rendering, the same component in both editions with zero branches.
4. v1 ships no gRPC/push-webhook/ListTasks/resubscribe; the size defense = the imports test.
5. Delegation notifications reuse the wake chain (auto run + trigger annotation); no bespoke scheduling.
6. The title is preset at creation time (the existing sessionMeta.Title omitempty field); sessionTitle is untouched.
7. ANP/DID/x402 explicitly not adopted (over-engineered for single-tenant).

**Open (settled during implementation, non-blocking)**:

1. The `session_created` SSE payload granularity (full summary vs id+workspace only) — leaning full summary (the frontend skips a second fetch).
2. Where the registry's explicit Skills declaration lives in the workspace (a standalone `a2a.yaml` vs CLAUDE.md front-matter) — leaning standalone file, to avoid polluting user docs.
3. The lifecycle of the loopback port/token file (drift across serve restarts) — leaning a stable path + content addressing so external tools like ANet node can rediscover.
4. The EE offline inbox's TTL/capacity policy — under the revocation-is-final principle, no auto-expiry, only a capacity cap; to be detailed in Batch E.

## 7. Final layering revision (2026-12-23, post-implementation refactor; three user rulings)

**Ruling 1: translate.go is deleted.** ContextIDToThreadID/ThreadIDToContextID are not semantics but a string prefix (the contextId and the ThreadID are two names for the same "session pin" at the engine layer; the host passes `WithThreadID(contextID)` directly); InputRequiredTask/PendingInput are deleted too, their construction inlined. The real translation (SDK enums ↔ vocabulary) moves to partners along with the wire face.

**Ruling 2: the SDK leaves the engine entirely; partners gains a fifth domain, `net`.** The structure is `partners/net/a2a` (the JSON-RPC face, with the grpc-forbidden defense test) + `partners/net/a2a/grpc` (the gRPC face, thin constructors, sharing the single Executor adaptation in internal/sdkexec with JSON-RPC — the SDK's gRPC handler reuses a2asrv.RequestHandler). engine's go.mod drops a2a-go: engine/a2a returns to being a stdlib+engine-internal leaf (the TestStdlibOnly defense); an upstream host requires partners/net and gets the full set, paying ~9MB only when importing the grpc subpackage. Release chain: engine first (carrying the new engine/a2a package) → partners/net tagged → the local replace in partners/net/go.mod removed.

**Ruling 3: the engine's exposed face = `WithAgent2Agent(*a2a.Capability)`, no NATIVE/REMOTE_JRPC mode enums.** The mode is a fact of the injection; an enum is a second source of truth and will drift. The Capability holds `Executor + []AgentCard` (late-bind: an empty shell at build time, the host Stores); `Capability.Toolset()` produces the delegate/list_agents/get_agent_card trio (the tool family moves up from internal/a2a into the engine — it is the fixed face of the A2A capability); agentbuild.Options.A2A hooks into extraTools at build time (the same road as scheduled.ExtraTools). internal/a2a narrows to: the Host seam, the Registry, the Inproc executor (name resolution moves in: metadata["workspace"] accepts path/display-name/suffix; the caller is enriched to session:→workspace:), LoopbackHandler (switched to the partners constructor). Complete's completeInertOptions contract test adds A2A to the rejection list (pure model calls carry no session face).

Post-refactor verification: engine/main-module/partners-net triple go test all green, partners-net jsonrpc+grpc roundtrips pass, the web is untouched (796 unit tests hold), both contract scripts pass, and the final binary is 45.1MB with a2a-go linked and zero grpc.
