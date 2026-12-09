# Engine Host Plane: Tool Layers, Agent Specs, and the Embedded API v0.2

Date: 2026-12-09
Status: draft

## Problem

Three embedding hosts (Sentia, Corpit, kbcli) audited `woca/engine` v0.1
against their needs. Every gap traces to one assumption: the zero value of
`engine.Options` is the CLI's posture, and the CLI's posture has no exit
seams. Concretely:

1. **Tool plane.** `WithTools` only appends after ~18 built-in tools that
   `agentbuild` hard-registers (`tools.NewRegistryWithExecutor`,
   build.go:254 + `defaultTools`). Hosts that own their tool surface
   (Sentia's RBAC tools, Corpit's capability-bound `corpit_*` tools, kbcli's
   `kb_search`) cannot remove built-ins, cannot declare permission
   categories, and hit the fail-closed trap: `tools.CategoryOf` maps unknown
   names to `CatShell`, so custom tools are denied in headless runs and
   refused by `readOnly` mode.
2. **Prompt plane.** `WithSystemPrompt` is `ExtraPrompt` appended to a
   prompt the engine builds internally (`sysFor(ws, model)`, cached per
   ws+model). Hosts that own the full prompt (Corpit per-agent, Sentia
   per-user-group, kbcli per-request) have no override or builder seam.
3. **Event plane.** `EventType` is assistant/user/result only. No token
   deltas (all three hosts), no content blocks / thinking, no tool
   start/end lifecycle events, no custom channel.
4. **Session plane.** `Ask` accepts only a prompt string (no per-turn
   handlers, no ctx-bearing interrupt callback); interrupts resolve only
   through a synchronous assembly-time handler (no cross-restart resume);
   history is private (no transcript import/export, no thread ID); cancel
   is `Close()` (runs session-end hooks, kills the session).
5. **Governance.** No in-flight budget/timeout controls; MCP server specs
   are `"name=command"` strings (no env/args/headers/transport); config
   paths root at the host user's home (`~/.woca`, `~/.claude` imports) —
   unacceptable for multi-agent server embedders.

Decision from the maintainer (this round): the engine keeps a **default
tool layer** with the current tools, and gains first-class composition so
upstreams assemble their own sets from it.

## Goals

- Hosts can: drop the builtin layer entirely, trim it by name, add host
  tools with declared permission categories, and preapprove individual
  tools (no prompt).
- One declarative `AgentSpec` syntax as the primary embedding entry;
  functional options remain and compile to the same spec.
- Prompt override (static), prompt builder (per-session, per-turn), and the
  existing append semantics — all three first-class.
- Token-level deltas, content blocks, tool lifecycle events, and a custom
  event channel in the streamed event vocabulary and `WireJSON`.
- Per-turn options on `Ask`; deferred (persistable) interrupts with
  `Resume`; transcript export/import with stable thread IDs; `CancelTurn`.
- In-flight budget/timeout governance; structured MCP server specs; config
  root isolation for server embedders.

## Non-goals

- No change to the CLI/serve/bridge forms: same flags, same defaults, same
  behavior. Everything here is opt-in; the zero value keeps today's
  posture.
- No new runtime request sniffing. Every fork between "CLI posture" and
  "host posture" is assembly-time (options/spec fields), never a branch on
  where a request came from.
- No fork changes required for delta streaming (route A below); if route A
  proves insufficient a separate spec covers the fork.
- Subagent/sandbox/EE planes unchanged.

## Design

### 1. Tool plane

#### 1.1 Layer model

The assembled toolset is three ordered layers; assembly order is unchanged
(builtin → integration → host), but every layer is now addressable:

| Layer | Contents | Control |
|-------|----------|---------|
| builtin | `defaultTools` (18) + Task family + goal/cron tools that `agentbuild` appends | `None` / `Only(names)` / `Omit(names)` / all (default) |
| integration | MCP + plugin tools | already opt-in (`MCPServers`, `Plugins`); host-import side governed by §6.3 |
| host | upstream tools | `ToolSpec.Extra` (supersedes `WithTools`, which remains as sugar) |

#### 1.2 Registry API (`engine/tools`)

```go
// NewEmptyRegistry builds a registry with NO builtin tools — only the
// shared plumbing (todo store, dir, file history, LSP pool, executor).
func NewEmptyRegistry(workdir string, x executor.Executor) *Registry

// NewRegistryWithTools builds a registry whose builtin layer is exactly
// the named builtins, in given order. Unknown names are an error.
func NewRegistryWithTools(workdir string, x executor.Executor, names ...string) (*Registry, error)

// RegisterCategorized adds a tool with a declared permission category.
func (r *Registry) RegisterCategorized(t coretools.Tool, cat Category)

// CategoryOf becomes an instance method: override table first, then the
// builtin static table, then CatShell (fail-closed, unchanged).
func (r *Registry) CategoryOf(name string) Category

// Unregister removes a tool (host trimming of already-built sets).
func (r *Registry) Unregister(name string)
```

The package-level `CategoryOf(name)` stays (static-table lookup) for
callers without a registry; permission decisions migrate to the instance
method so declared categories take effect. Callers today:
`agent` package permission guard, `agentbuild` mode checks — they receive
the registry (already in scope at those sites) and switch to
`r.CategoryOf`.

`NewRegistry` / `NewRegistryWithExecutor` / `NewRegistryWithBackground`
keep their current behavior (full builtin layer) — the CLI path is
byte-identical.

#### 1.3 Engine-side control (`engine.Options`)

```go
// BuiltinTools selects the builtin layer: nil = all (default),
// non-nil = exactly these names (Task-family and goal/cron names are
// addressable here too).
BuiltinTools []string

// DisableBuiltinTools drops the builtin layer entirely (host-only sets).
DisableBuiltinTools bool

// ToolCategories declares categories for host tools (and overrides for
// builtins). Applied to the assembled registry before the run.
ToolCategories map[string]tools.Category

// ToolRegistry, when set, is the assembled registry verbatim — full host
// ownership (Corpit's WithToolRegistry). Agentbuild skips its own
// construction. Lifecycle (Close) transfers to the engine.
ToolRegistry *tools.Registry

// PermissionSpec gains Preapproved (§1.4).
```

Options sugar:

```go
func WithoutBuiltinTools() Option                        // DisableBuiltinTools
func WithBuiltinTools(names ...string) Option            // Only
func WithoutTools(names ...string) Option                // Omit (applied to the final assembled set)
func WithToolCategory(name string, cat tools.Category) Option
func WithToolRegistry(reg *tools.Registry) Option
func WithPreapprovedTools(names ...string) Option        // see §1.4
```

Naming note: this unifies the three hosts' proposals — Sentia's
`WithToolSet`/`WithoutBuiltinTools`, Corpit's `WithToolRegistry`/
`WithToolAllowlist`, kbcli's `NewRegistryWithTools`/`DisableDefaultTools`.
"Builtin" is the engine's own vocabulary (the tools it ships), so it is
allowed in the public API; host tools stay "host tools".

#### 1.4 Permission interactions

- **Category resolution order** (authoritative): registry override table →
  builtin static table → `CatShell`. Fail-closed for unknowns is unchanged.
- **readOnly mode**: a tool passes iff `CategoryOf(name).ReadOnly()` or the
  category is `CatMeta`. With declared categories this now lets host tools
  pass (kbcli's `kb_search` as `CatRead`) and keeps undeclared host tools
  out — the host opts in per tool, no blanket trust.
- **Preapproved** (`PermissionSpec.Preapproved`, sugar
  `WithPreapprovedTools`): per-tool permanent allow grant, equivalent to
  the user answering "always allow" once. Semantics:
  - applies in `default`, `acceptEdits`, `readOnly` modes (a preapproved
    write-category tool passes readOnly — the host declared trust);
  - `bypassPermissions` already allows everything (no-op);
  - `plan` mode keeps its own restrictions (plan semantics win over
    preapproval);
  - still audited and still emitted as tool lifecycle events (§4.3) —
    preapproval skips the prompt, not the observation.
- Headless default (no interrupt handler) unchanged: everything not
  preapproved and not category-safe is denied.

### 2. AgentSpec — the declarative agent syntax

`AgentSpec` is the single declarative source of truth for one assembled
agent. Functional options compile into it; both entries produce identical
assemblies.

```go
// engine/spec.go

// ModelSpec names the model: provider strings + key/URL, or a host-owned
// ChatModel instance (provider strings then only label prompts).
type ModelSpec struct {
    Name     string
    Provider string
    APIKey   string
    BaseURL  string
    Fallback string
    Model    language.ChatModel // wins over the strings
}

// PromptSpec: exactly one strategy. Builder, when set, wins over Override;
// both bypass the ws+model prompt cache. Extra appends to whatever the
// winning strategy (or the engine default, when both are empty) produces.
type PromptSpec struct {
    Override string
    Builder  func(ctx context.Context, ws string) string
    Extra    string
}

// ToolSpec composes the three layers. Builtin: nil = all; *None = drop the
// layer; *Only = exactly these; Omit subtracts from the final set.
type ToolSpec struct {
    Builtin *BuiltinSelection       // nil | None | Only(...) | All
    Omit    []string                // subtract by name after assembly
    Extra   []ToolDecl              // host tools, ordered, with categories
    Registry *tools.Registry        // full ownership; ignores the above
}

type ToolDecl struct {
    Tool     coretools.Tool
    Category tools.Category         // required; zero value is an error
}

// BuiltinSelection helpers:
func BuiltinAll() *BuiltinSelection
func BuiltinNone() *BuiltinSelection
func BuiltinOnly(names ...string) *BuiltinSelection

// PermissionSpec is the mode plus per-tool grants.
type PermissionSpec struct {
    Mode        string   // default | acceptEdits | bypassPermissions | readOnly | plan
    Preapproved []string // §1.4
    AllowCommands []string
    DenyCommands  []string
}

// BudgetSpec governs a turn in flight (§6.1).
type BudgetSpec struct {
    MaxCostUSD  float64       // 0 = uncapped
    WallClock   time.Duration // 0 = uncapped
    IdleTimeout time.Duration // 0 = uncapped
    GracePeriod time.Duration // wind-down after a limit fires
}

type AgentSpec struct {
    Name       string        // labels telemetry, approval cards, logs
    Model      ModelSpec
    Prompt     PromptSpec
    Tools      ToolSpec
    Permission PermissionSpec
    Budget     BudgetSpec
    Workdir    string
    Sandbox    string
    MCPServers []MCPServerSpec // §6.2
    Memory     MemorySpec      // none | engine (default)
    Storage    StorageSpec     // checkpoint saver; default in-process
    Interrupts InterruptSpec   // handler | deferred (§5.3)
    Logging    LogSpec
}
```

Entry points (old ones unchanged):

```go
func NewEngine(ctx context.Context, spec AgentSpec) (*Engine, error)
func StartSession(ctx context.Context, spec AgentSpec) (*Session, error) // one-conversation sugar, owns the engine
```

`AgentSpec.Compile() []Option` is exported so hosts can mix: a spec plus
spot options. `Options` grows the same fields (§1.3, §3, §6); the
functional layer never diverges from the spec layer.

### 3. Prompt plane

`agentbuild`'s `sysFor` gains one precedence chain:

```
PromptSpec.Builder   (per session/turn, uncached)
  > PromptSpec.Override (static replacement, uncached)
    > engine default (sysFor as today, ws+model cache)
+ PromptSpec.Extra appended last (today's WithSystemPrompt semantics)
```

- Override/Builder outputs are used verbatim — no harness banner, no skill
  preamble injection, no style wrapper. The host owns the whole prompt.
- Builder receives `(ctx, ws)` and is called once per turn; results are not
  cached (kbcli's per-request evidence prompts).
- `WithSystemPromptOverride(string)` and `WithSystemPromptBuilder(fn)` are
  the option sugar.
- Contract guard: when Override/Builder is active, the agent must NOT call
  `SetSystemPrompt`-style mid-run mutations; the engine enforces
  (builder wins on every turn, making mid-run mutation moot).

### 4. Event plane

#### 4.1 Vocabulary

```go
const (
    EventAssistant     EventType = "assistant"       // unchanged
    EventUser          EventType = "user"            // unchanged
    EventResult        EventType = "result"          // unchanged
    EventModelDelta    EventType = "model_delta"     // text delta
    EventReasoningDelta EventType = "reasoning_delta" // thinking delta
    EventToolStart     EventType = "tool_start"
    EventToolEnd       EventType = "tool_end"
    EventCustom        EventType = "custom"
    EventInterrupt     EventType = "interrupt"       // deferred-mode pause notice (§5.3)
)
```

#### 4.2 Deltas and content blocks

Route decision (route A, no fork changes): the engine wraps the host's (or
built) ChatModel in a delta tap when `WithStreamDeltas()` is set. The tap
implements `language.ChatModel`, forwards chunks as they arrive, and
emits delta events onto the turn's event channel synchronously in
invocation order (caller goroutine — ordered by construction).

```go
type Delta struct {
    Text      string `json:"text"`
    BlockType string `json:"block_type"` // "text" | "thinking" | "tool_call"
    RunID     string `json:"run_id"`     // model-call ordinal within the turn
}

type Event struct {
    Type    EventType
    Message *Message
    Result  *Result
    Delta   *Delta
    Tool    *ToolEvent   // §4.3
    Custom  *CustomEvent // §4.4
    InterruptInfo *Interrupt // EventInterrupt payload
}
```

Contract:

- Deltas are refinement: every assistant message event is still emitted in
  full after its deltas (hosts may consume only deltas and skip whole
   messages; `WireJSON` emits both so laggards can ignore `model_delta`).
- A model call's deltas are bracketed by its `RunID`; the turn's round
  boundary is the following assistant/tool events — kbcli's "drop the
  tool-round preamble" consumes deltas scoped by RunID.
- `Message` gains `ContentBlocks []ContentBlock` (text / thinking /
  tool_use, mirroring the fork's block types) so structured output survives
  the public shape.

`WireJSON` gains one line per new type (`{"type":"model_delta","delta":{…}}`,
`{"type":"tool_start","tool":{…}}`, `{"type":"custom","custom":{"type":…,"data":…}}`,
`{"type":"interrupt","interrupt":{…}}`); existing three lines unchanged.

#### 4.3 Tool lifecycle

```go
type ToolEvent struct {
    CallID string         `json:"call_id"`
    Name   string         `json:"name"`
    Args   map[string]any `json:"args,omitempty"`     // start
    Denied bool           `json:"denied,omitempty"`   // end: refused by permission gate
    Err    string         `json:"error,omitempty"`    // end: tool error text
    Result string         `json:"result,omitempty"`   // end: result summary (truncated)
    Ms     int64          `json:"duration_ms"`        // end
}
```

Emitted at the tool-node guard (Before/After decision points) — the same
sites the CLI's TUI feeds from. `tool_end.denied` covers permission
refusals (kbcli's citation ledger) and `Err` covers tool failures. Ordered
with the stream, caller goroutine.

Go-callback twin (Corpit), same emission site:

```go
WithPostToolObserver(func(ctx context.Context, name string, args map[string]any, res *ToolEvent))
```

#### 4.4 Custom channel and event sink

Host tools push events onto the turn's stream through a context-scoped
sink:

```go
// engine/eventsink.go
func WithEventSink(ctx context.Context, sink EventSink) context.Context
func EventSinkFrom(ctx context.Context) EventSink

type EventSink interface {
    Emit(eventType string, data any) // marshals to CustomEvent; no-op when absent
}

type CustomEvent struct {
    Type string          `json:"type"` // host-chosen, non-reserved
    Data json.RawMessage `json:"data"`
}
```

Reserved types (the `EventType` constants) are rejected at `Emit`. The
engine injects the turn-scoped sink into the tool-invocation context;
`pluginrt`-style plumbing is unnecessary for hosts.

### 5. Session plane

#### 5.1 Turn options

```go
func (s *Session) Ask(ctx context.Context, prompt string, opts ...TurnOption) (<-chan Event, error)

func WithTurnInterruptHandler(f func(ctx context.Context, i Interrupt) (any, error)) TurnOption
func WithTurnRetryObserver(f func(ctx context.Context, attempt int, err error)) TurnOption
func WithTurnPromptBasis(...) TurnOption // reserved for kbcli run-scoped prompt inputs
```

Variadic keeps the existing two-arg calls source-compatible. Turn options
override assembly-time settings for exactly one turn. `Interrupt` gains a
`Context context.Context` field? No — the ctx arrives as the handler's
first argument (the turn's run ctx), keeping the struct a pure value.

#### 5.2 CancelTurn and thread identity

```go
func (s *Session) CancelTurn()          // cancels the in-flight turn; no session-end hooks; session reusable
func (s *Session) ID() string           // stable thread ID (checkpoint key)
func (s *Session) Transcript() []Message
```

`CancelTurn` flushes a best-effort `EventResult` (subtype `cancelled`,
today's cancellation path) and leaves the session open for the next `Ask`.

#### 5.3 Deferred interrupts (cross-restart confirmation)

```go
type InterruptSpec struct {
    Handler func(Interrupt) (any, error) // synchronous (today's only mode)
    Deferred bool                          // pause and wait for Resume
}

func WithDeferredInterrupts() Option

func (s *Session) PendingInterrupts() []Interrupt
func (s *Session) Resume(ctx context.Context, answers ...CardAnswer) (<-chan Event, error)
```

Deferred mode: the turn goroutine parks on an internal channel instead of
calling a handler. The event stream carries `EventInterrupt` with the full
card view (already serializable — `Interrupt` is a value type with an NS
key), then stays open. `Resume` validates the answers against pending NS
keys, translates them (existing `translateAnswer` path), and continues the
run. Restart recovery: `PendingInterrupts()` state is reconstructable from
the checkpoint (pause cards are already checkpointed by the graph-native
HITL design); `WithThreadID(id)` + `WithTranscript(msgs)` rehydrate a
session whose deferred pause answers itself after restart. Sentia's
`confirmation_request` card is `EventInterrupt` on the wire.

#### 5.4 History ownership

```go
func WithTranscript(msgs []Message) Option // seed history (kbcli/Corpit import)
func WithStatelessTurns() Option           // each turn sees only its own prompt; s.history never accumulates
func RunWithMessages(ctx context.Context, msgs []messages.Message, opts ...Option) (*Session, error)
```

- `RunWithMessages` is the kbcli form: host supplies the complete message
  slice (its own system message included); the engine's system-prompt
  insertion is skipped and the slice is the turn's entire input. Requires
  the host's system message to be `msgs[0]` (validated).
- `WithStatelessTurns` is the Corpit form: every turn runs on
  `[]messages.Message{Human(prompt)}`; checkpointing still records the
  turn (audit), but the next turn starts empty.
- `Transcript()` returns the session's accumulated public-shape messages
  (assistant + tool results), exportable and re-seedable via
  `WithTranscript` on a fresh session (Sentia's DB round-trip).

### 6. Governance

#### 6.1 Budget and timeouts (BudgetSpec, §2)

Enforced in the runner loop, checked per model call and per tool event:

- `MaxCostUSD`: cumulative cost estimate (existing `cost.Estimate`) over
  the turn; exceeding aborts with `EventResult{Subtype: "budget_exceeded",
  IsError: true}`. `runner.TokenBudget` (runner.go:50) is exposed as the
  output-token facet of the same check.
- `WallClock`: turn deadline from first model call.
- `IdleTimeout`: reset on every event (delta, tool event, message); fires
  when the run goes quiet.
- `GracePeriod`: after any limit fires, in-flight tool invocations get the
  grace window to complete before hard cancel (matches Sentia's execgov
  semantics); the result event reports partial transcript state.

Option sugar: `WithMaxCostUSD`, `WithWallClockTimeout`, `WithIdleTimeout`,
`WithGracePeriod`.

#### 6.2 Structured MCP specs

```go
type MCPServerSpec struct {
    Name      string
    Transport string            // "stdio" | "sse" | "http"
    Command   string            // stdio
    Args      []string          // stdio
    Env       map[string]string // stdio
    URL       string            // sse | http
    Headers   map[string]string // sse | http
}

func WithMCPServerSpecs(specs ...MCPServerSpec) Option
```

`ConnectMCP` (layers.go:325) gains the structured branch; the
`"name=command"` string form keeps working (parsed into a stdio spec) —
CLI unchanged.

#### 6.3 Config root and host imports (Corpit)

```go
func WithConfigRoot(dir string) Option     // all ~/.woca-derived paths derive from dir
func WithoutHostImports() Option           // skip claude skills sync, Claude MCP import, host hooks layer
```

Every `home/.woca` path in `agentbuild` (settings, skills, agents, managed
plugins, mcp.json, hooks) derives from the config root; `WithoutHostImports`
additionally skips the `claudeenv` import pipeline and the host-level
layers, leaving only workdir-scoped layers (`.woca` in the workdir). The
CLI passes neither (home root, imports on).

#### 6.4 Rounds, retries, middleware

- `WithMaxToolRounds(n)`: model-call rounds (kbcli's `MaxIterations`);
  compiled to the recursion limit with the calibrated supersteps-per-round
  factor; `GraphRecursionError` maps to `Result.Subtype =
  "max_rounds_reached"` (non-error? — see Open questions).
- `Result.Retryable bool` + wire field: set when the failure was a stream
  infrastructure error (kbcli's RetryStream fallback gate).
- Tool-call dedup: verify the graph's tool node already dedups repeated
  identical calls within one round; if not, ship
  `WithToolCallMiddleware(func(next ToolCallFunc) ToolCallFunc)` as the
  generic seam (kbcli's `dedupeToolCallsMiddleware` equivalent). Only
  shipped if verification finds the gap.

#### 6.5 Go-level harness callbacks (Corpit)

```go
func WithStopValidator(f func(ctx context.Context) string) Option    // "" = pass; else block reason (Stop-gate)
func WithCompactContext(f func(ctx context.Context) string) Option   // injected at PreCompact
```

These are the Go twins of hook commands, run in-process at the same
emission points `hooks.Runner` uses; both compose with (run after)
configured shell hooks.

#### 6.6 One-shot completion

```go
func Complete(ctx context.Context, system, user string, opts ...Option) (string, error)
```

Builds only the model (Options' model fields or `ChatModel`), invokes
once, returns text. No graph, tools, hooks, permissions, memory, or
checkpointing. kbcli's condense/translate/rerank lane.

### 7. Compatibility

- Zero-value `Options` and every existing public symbol keep their
  behavior; all new fields have zero = today's semantics.
- `CategoryOf` package function stays; permission call sites migrate
  internally (no public break).
- Wire: the existing three event lines are byte-compatible; new event
  types are additive. Hosts parsing strictly (eval harness) ignore
  unknown types already.
- CLI/serve/bridge binaries compile and behave identically; the
  `NewRegistry*` family keeps current signatures.

## Testing

- Registry: `NewEmptyRegistry` (no builtins), `NewRegistryWithTools`
  (subset + unknown-name error), `RegisterCategorized` +
  `Registry.CategoryOf` precedence chain, `Unregister`.
- Permission matrix: category × mode × preapproved (including plan-mode
  precedence and readOnly + preapproved write).
- Prompt: override/builder/extra precedence; cache bypass under builder;
  host prompt contains no harness banner when overridden.
- Events: tap wrapper forwards deltas in order; assistant event follows
  its deltas; RunID bracketing; `WireJSON` shapes for all new types;
  reserved-type rejection in `EventSink`.
- Session: `CancelTurn` then `Ask` again; deferred interrupt → park →
  `EventInterrupt` → `Resume` (each card kind); restart rehydration
  (thread ID + transcript + pending interrupts from checkpoint);
  `WithStatelessTurns` (two asks, second sees only its prompt);
  `RunWithMessages` (host system message honored, engine insertion
  skipped).
- Budget: cost/wall/idle each firing mid-run with grace-period partial
  result; `budget_exceeded` subtype.
- MCP spec: stdio/sse/http branches; string form equivalence.
- Config root: path derivation table test (no `os.UserHomeDir` under a
  set root); `WithoutHostImports` skips imports (assert no `claudeenv`
  calls, no host layers loaded).
- `Complete`: single invoke, no side effects (no checkpoint writes, no
  tool registrations).
- Live smoke (`livetest`): extend the real-model suite with a
  delta-streaming proof and a deferred-interrupt round trip.

## Rollout batches

1. Tool plane (§1) — registry API + engine options + permission matrix.
2. AgentSpec + prompt plane (§2, §3).
3. Event plane (§4) — lifecycle + custom first, deltas after the tap
   wrapper lands.
4. Session plane (§5) — Ask options, CancelTurn, transcript/stateless,
   then deferred interrupts.
5. Governance (§6) — budget, MCP specs, config root, callbacks, Complete.

## Open questions

1. `max_rounds_reached`: error result (today's `GraphRecursionError`
   posture → kbcli's `LimitReached` treats it as a distinct outcome, not a
   failure) — proposed: non-error result subtype with partial transcript;
   confirm.
2. Dedup verification outcome (§6.4) decides whether the middleware seam
   ships in batch 5 or drops.
3. Delta tap vs fork stream mode: route A assumed; if thinking-block
   deltas prove lossy through the wrapper chain, route B (fork messages
   stream mode) is a separate spec against the fork repo.
4. `WithTranscript` seeding + checkpointer interaction: seeded history
   lives only in the session slice until the first turn checkpoints —
   acceptable, or persist the seed on open? Proposed: persist on open when
   a saver is configured (restart-visibility for Sentia).
