---
name: workflows
description: "Use when writing or revising a WorkflowRun graph: sizing the fan-out, typing task answers with schemas, gating loops on commands, branching on typed results, what belongs in a workflow versus the Task tool, and the report shape a settled run returns."
---

# Authoring workflows

`WorkflowRun` executes a graph you author: parallel subagent tasks,
deterministic command gates, and a final report, orchestrated without
spending this conversation's context. Submit one graph as JSON; the run
settles and its report returns as the tool result. A card in the chat
shows the run's nodes and their states while it goes.

## When to use what

| The request | The tool |
| --- | --- |
| One thing delegated to one agent | `Task` |
| A few independent lookups, nobody reading anybody's answer | `Task`, in parallel |
| The user names a workflow — "workflow" / 工作流 — or asks for repo-wide review, migration, or anything whose shape is many units of the same work | `WorkflowRun` |
| You want a workflow without the user asking for one | Don't: only an explicit request starts a workflow |

## The graph vocabulary

Three node types:

- **task** — one derived agent conversation. `{"id":"survey","type":"task",
  "agent":{"name":"surveyor","persona":"..."},"prompt":"list the changed
  files","schema":{"fields":{"files":{"type":"array"}}}}`. The agent name is
  the identity: tasks sharing a name share one conversation (one calibrated
  judge stays consistent); on a fan-out the name may template `{{item}}` so
  each item gets its own. The persona is frozen at first use.
- **command** — a deterministic check the harness itself runs:
  `{"id":"test","type":"command","command":{"cmd":"make","args":["test"],
  "timeout_ms":60000}}`. The exit code is a value you branch on; never ask
  a subagent to relay a check a command can decide.
- **report** — the final handoff, `{{node}}` / `{{node.field}}` templated
  from prior results. Exactly one, always last.

Three edge types:

- **seq** (default) — the target runs once the source settles.
- **fan** — `{"type":"fan","over":"files"}`: one target instance per item
  of the source's structured result list, `{{item}}` bound per instance.
  The count is data-decided: the model declares the dimension, the data
  decides how many run. The fan edge is the target's only incoming edge.
- **cond** — `{"type":"cond","when":{"path":"exitCode","op":"ne",
  "value":0}}`: the target runs when the predicate holds on the source's
  result (ops: eq ne in exists gte lte empty). A cond edge pointing
  backwards is a **bounded loop**: `{"from":"critique","to":"draft",
  "type":"cond","when":{"path":"approved","op":"eq","value":false},
  "max_rounds":3}` re-runs the body until approved or the bound; the
  forward edges out of a loop deliver only on its final round.

## Sizing and judgment

- Fan out over what an earlier task returns, not over a guessed count: a
  survey task answers `{"files":[...]}` and the fan decides how many
  reviewers run.
- Type the answers you branch on: a schema (`enum` for verdicts, `number`
  for scores) turns a vague reply into a predicate input. Answers come
  back as JSON objects.
- Gate loops on commands where a command can decide (`make test` decides
  what prose cannot); bound every loop.
- A fresh task per unit of work; the same agent name only where calibrated
  consistency is worth the serialization (asks on one name queue FIFO).
- The report is the deliverable the user reads: conclusion first, findings
  with their evidence, then what was not covered.

## Failure and retry

An invalid graph is refused whole with the reasons — fix and resubmit. A
run that fails names the failing node. Relaunching the same graph in the
session replays settled nodes from the journal at zero cost, so a retry
after a failure re-pays only the unfinished part; change a prompt and that
task (and its downstream) re-runs. Keep agent names stable and prompts
byte-stable across retries — those are the journal's keys.
