# Functional regression (personal + enterprise)

A reproducible, ordered check framework that exercises the real binaries
and the real enterprise stack end to end — no mocks above the model
provider, which is the scripted `fakemodel` (Anthropic Messages SSE wire
shape, same contract as `e2e/sandboxlab/fakemodel`, pinned there against
the real partner).

## Run

```sh
e2e/regression/run.sh                # full: stages 00..08 in order
e2e/regression/run.sh 03             # a single stage (number or full name)
e2e/regression/run.sh 01 07          # a slice (needs stage-04 facts for 05)
REG_SKIP_E2E=1  e2e/regression/run.sh   # skip the browser suite (02)
REG_SKIP_UNIT=1 e2e/regression/run.sh   # skip go test ./... in stage 01
REG_KEEP=1      e2e/regression/run.sh   # leave processes/stack up for debugging
REG_KEEP_HOME=1                        # stage 03 keeps its WOCA_HOME/workspace
```

Requires OrbStack (or any Docker engine), go, bun, curl, jq, git, free
ports 13884/13885/13886 (personal) and 8080/9082/9083/9086/9091/8453/3490
(enterprise compose defaults). First run builds everything (roles as
linux packages via `make dist-role`, console SPAs via `make ee-web`,
the ladym dict image) — later runs are incremental.

## Stages

| # | Stage | Covers |
|---|-------|--------|
| 00 | `00-preflight` | deps, docker engine, free ports, clean runtime dir |
| 01 | `01-build` | `go build ./...` (+ `go test ./...` unless REG_SKIP_UNIT), regression binaries, `make ee-web`, linux `dist-role` for all seven roles |
| 02 | `02-browser-e2e` | `make e2e` — the Playwright five-form suite (personal / bridge / edge / relay / native shim) over the Go labs |
| 03 | `03-personal` | personal edition, black-box on real `woca serve`: provider via `PUT /api/settings`; plain chat; tool round through the graph supersteps (model → hooks → approval → tools) with a **HITL approval answered over the API**; PostToolUse hook marker in the tool result; workspace skill listed; stdio **MCP stub bound and executed** (`mcp__mcpstub__echo`); plugin catalog + enable via `/api/plugins` |
| 04 | `04-ent-console` | enterprise dev compose stack (pg/nats/nacos/ladym/config/ops/edge/tenant/scheduler/worker): gated console logins (wrong password 401), provider key + base URL via the config console, model preset, config pack in the registry carries provider+key, roles live, tenant + `woca_` key + one-time enrollment token via the ops console |
| 05 | `05-ent-client` | the enterprise client path: bridge enrolled via the one-time token, wrong `woca_` key rejected at the edge, login at `:8453`, **full conversation through the tunnel** (edge → bridge → scripted model) with the approval interrupt answered through the tunnel, workspace file verified inside the bridge container |
| 06 | `06-plugins` | org plugin loading: `woca plugin install mindforge-en@https://github.com/projanvil/MindForge` (Claude-style marketplace), listed, and its **skills AND agents load into the session surface** (`/api/completions`); chat still works with the plugin loaded |
| 07 | `07-compaction` | context compaction on real `woca serve`: auto-compaction at run start (SSE `compaction` event ahead of the first model output, summary persisted with the transcript, title kept, conversation continues); manual `/compact` (summary + latest turn + command turn); its single-turn refusal; the derived default threshold across a **model switch to a smaller context window** (~110k tokens of history: no compaction under `glm-4.6`, threshold 160000 → 102400, the first run after the switch compacts before its own model request — read off the fake's request log). Runs against a real provider too (below) |
| 08 | `08-personal-api` | the personal form's HTTP surface beyond chat, black-box on real `woca serve`: liveness/SPA fallback; agent controls (state, thinking level, quota, stats, model presets); sessions (list, delete); run lifecycle (queueing behind a busy session, cancel, SSE replay, steering, the global stream); a denied approval; `/undo`/`/redo` and the changes review; truncation; workspace tree and file preview; the folder browser; goal mode; the activity surface (background shell, scheduled prompt, background task); `/btw`; claude-env import; web-search settings; memory; relay status; plugin install errors. Accepts the same `REG_REAL_*` env as stage 07 |

## Assets

- `fakemodel/` — scripted Anthropic-Messages fake; markers `woca-reg:chat`
  (Write tool round) and `woca-reg:mcp` (MCP echo tool round) route on the
  FIRST user message only (recorded episode text in injected memory must
  not misroute the script). A request opening with the harness's
  summarization prompt gets `woca-reg:summary` (stage 07). It speaks SSE
  only — which is what the conversation and the summarizer both use.
- `mcpstub/` — minimal stdio MCP server (initialize / tools/list /
  tools/call) proving the agent's MCP integration executes a real server.
- `ent.env` — fixed compose environment (passwords, gated console
  credentials `reg-admin`/`reg-console-pass`, ports). The enrollment
  token is minted by stage 04 and injected via `DEV_ENROLL_TOKEN`.
- `stages/*.sh` — one script per stage; `lib.sh` holds the shared
  helpers (audit log, SSE capture/parse, port/process registries,
  cross-stage facts in `state.env`) plus the `ph_*` personal harness
  (`ph_setup`/`ph_cleanup` scratch home+workspace and a fake model,
  `ph_start_serve`, `ph_configure`/`ph_configure_glm`, `ph_new_session`,
  `ph_run_start`/`ph_wait_run`/`ph_run_capture`, `ph_assert`,
  `ph_wait_sse`/`ph_capture` SSE taps, `ph_session_json`/
  `ph_session_shape`/`ph_last_ai`/`ph_opens_with_summary` transcript
  probes) shared by stages 03/07/08.
- Runtime state lands in `e2e/.runtime/regression/` (logs, SSE captures,
  cookie jars, pids, `audit.log`).
- Evidence mode: stage 02 runs Playwright with `WOCA_E2E_EVIDENCE=1`
  (trace/screenshot/video on, HTML+JUnit reports) and lands the JUnit
  XML in `$LOGS/e2e-junit.xml`; proxy env vars are stripped so the
  localhost readiness probe is not routed through a corporate proxy.

## Stage 07 against a real provider

The compaction stage is also the real-model smoke test. Point it at a
provider and it runs the same four scenarios with structural assertions
only (no reply text is matched):

```sh
REG_REAL_PROVIDER=glm REG_REAL_MODEL=glm-4.6 REG_REAL_API_KEY=<key> \
REG_REAL_SWITCH_MODEL=glm-4.5 e2e/regression/run.sh 01 07
```

`REG_REAL_BASE_URL` overrides the endpoint (empty: the provider's official
one). The model-switch scenario reads about 110k tokens of history through
the provider (roughly 0.45M input tokens) and needs the starting model's
context window to be larger than the switch model's, or unknown; leave
`REG_REAL_SWITCH_MODEL` out to skip it. The scratch home that holds the key
is removed when the stage passes (`REG_KEEP=1` keeps it).

## Findings that came out of building this

- **Fixed**: plugin agents never surfaced in the per-workspace agent set
  (serve mode resolves definitions through `AgentsFor`, which only loaded
  workspace agents — plugin agents were spawnable by explicit
  `subagent_type` but invisible to discovery). `agentbuild` now appends
  the plugin defs behind the workspace's own (same-name workspace def
  wins); pinned by `TestPluginAgentsSurfaceInWorkspaceAgentSet` and
  stage 06.
- **Fixed**: answers buffered in the resume window (between a partial
  answer and the re-park) never emitted `interrupt_resolved` — the SSE
  contract says it fires on every accepted answer. The buffered path in
  `Run.answer` now emits it.
- **Fixed (stage 07, first run)**: the summarizer called the model without
  streaming, a transport the conversation never uses — against the SSE-only
  fake every compaction failed while chat worked. Summaries stream now
  (`agent.SummarizeWithModel`), pinned by `TestSummarizerStreamsLikeTheConversation`.
- **Fixed (stage 07)**: `agentbuild.RebuildModel` never committed the
  configuration it built the model from, so after a model switch
  `GET /api/agent`, the context endpoint's `context_window`, the thinking
  levels and the cost estimate kept naming the startup model.
- **Fixed (isolation)**: the personal stages ran `woca serve` with
  `WOCA_HOME` alone, but the personal form files sessions under
  `$HOME/.woca/sessions` — the regression's transcripts landed in the
  developer's real session list. The stages override `HOME` too and start
  serve with `--no-browser` (a tab of the chat UI files its own empty
  session).
- **Quarantined flake (open ticket)**: `hitl.spec.ts` "two parallel child
  approvals, session grant, deny, subagents tab" — pre-existing (fails at
  4200c003, predating the current work), mostly-red on fast machines. The
  BACKEND chain is proven correct by an API-level repro of the exact
  scenario (grant collapses the sibling ask, both children run,
  "Fan-out complete." within ~4s) and by stage 03's approval round; the
  UI layer intermittently keeps the card stack rendered after the
  optimistic clear. Stage 02 excludes this one case
  (`--grep-invert`) with `--retries=1` for the rest; needs headed
  debugging.
- **Known artifact (not asserted)**: `config_lagging` in
  `GET /api/config/status` flaps true in the shared-DB dev topology —
  roles materialize delivered packs back into the same PG (restamping
  `updated_at`), so the live generation forever chases the ack
  generation. The stage asserts the real contract instead: roles live
  and the registry pack carries the operator's provider. Follow-up
  ticket: pack generation should fingerprint the exported content, not
  the live store sums.
