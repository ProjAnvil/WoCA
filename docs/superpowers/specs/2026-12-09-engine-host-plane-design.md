# Engine Host Plane: Tool Layers, Agent Specs, and the Embedded API v0.2

Date: 2026-12-09
Status: implemented (all batches including 3b delta streaming and the
  cross-restart deferred-interrupt rehydration, on fork v0.16.1)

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
5. **Governance.** No in-flight run limits (time-based controls; the
   output-token budget is unexposed); MCP server specs
   are `"name=command"` strings (no env/args/headers/transport); config
   paths root at the host user's home (`~/.woca`, `~/.claude` imports) —
   unacceptable for multi-agent server embedders.

Decision from the maintainer (this round): the engine keeps a **default
tool layer** with the current tools, and gains first-class composition so
upstreams assemble their own sets from it.

## Goals

- Hosts can: drop the builtin layer entirely, trim it by name, add host
  tools with declared permission categories, and let host allow/deny/ask
  rules resolve prompts without new vocabulary.
- One declarative `AgentSpec` syntax as the primary embedding entry;
  functional options remain and compile to the same spec.
- Prompt override (static), prompt builder (per-session, per-turn), and the
  existing append semantics — all three first-class.
- Token-level deltas, content blocks, tool lifecycle events, and a custom
  event channel in the streamed event vocabulary and `WireJSON`.
- Per-turn options on `Ask`; deferred (persistable) interrupts with
  `Resume`; transcript export/import with stable thread IDs; `CancelTurn`.
- In-flight run limits and disposal (wall clock, idle timeout, cancel
  grace — no cost caps); structured MCP server specs; config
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
- **No cost budgeting.** The engine cannot price arbitrary host models
  (`WithChatModel` installs instances whose pricing it never sees), so
  MaxCostUSD-style caps are out of scope; monetary governance stays with
  the host, which owns the provider account. `cost.Estimate` remains a
  post-hoc report for models it knows.
- Subagent/sandbox/EE planes unchanged.

## Design

### 1. Tool plane

#### 1.1 Layer model

The assembled toolset is three ordered layers; assembly order is unchanged
(builtin → integration → host), but every layer is now addressable:

| Layer | Contents | Control |
|-------|----------|---------|
| builtin | `defaultTools` (18) + Task family + goal/cron tools that `agentbuild` appends | `Use(names...)` / `UseBuiltin(except...)` / nil = whole layer (default) |
| integration | MCP + plugin tools | already opt-in (`MCPServers`, `Plugins`); host-import side governed by §6.3 |
| host | upstream tools | `ToolDecl{Tool, Category}` entries in the flat `Tools` list |

#### 1.2 Registry API (`engine/tools`)

```go
// NewEmptyRegistry builds a registry with NO builtin tools — only the
// shared plumbing (todo store, dir, file history, LSP pool, executor).
func NewEmptyRegistry(workdir string, x executor.Executor) *Registry

// NewRegistryWithBuiltins builds a registry whose builtin layer is exactly
// the named builtins, in given order. Unknown names are an error that
// lists the valid names (see BuiltinNames).
func NewRegistryWithBuiltins(workdir string, x executor.Executor, names ...string) (*Registry, error)

// BuiltinNames lists the default layer's tool names (Use/UseBuiltin feed).
func BuiltinNames() []string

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

`Options` does not re-declare the spec's vocabulary — it embeds the
grouped structs verbatim, so there is exactly one definition per knob:

```go
type Options struct {
    // ...existing scalar fields (Workdir, PermissionMode folds into
    // Permission below, Sandbox, ...) stay as they are...
    Model      ModelSpec
    Prompt     SystemPrompt      // nil = DefaultPrompt
    Tools      []ToolDecl        // nil = UseBuiltin
    ToolRegistry *tools.Registry
    Permission PermissionSpec    // subsumes PermissionMode + AllowCommands/DenyCommands
    Limits     LimitsSpec        // subsumes MaxTurns/MaxTokens stays separate (per-call)
    Interrupts InterruptSpec     // subsumes OnInterrupt (migrated to InterruptHandler)
    Memory     MemorySpec        // subsumes DisableMemory/MemoryEngine
    Storage    StorageSpec       // subsumes CheckpointSaver
    Logging    LogSpec           // subsumes LogOutput/LogLevel
    // ExtraTools is REMOVED — superseded by Tools (see Compatibility).
}
```

Options sugar:

```go
func WithTools(ts ...ToolDecl) Option                    // the Tools list (host tools + builtin refs mixed)
func WithToolRegistry(reg *tools.Registry) Option
func WithPermissionRules(r permissions.Rules) Option     // sets Permission.Rules (§1.4)
func WithInterruptHandler(h InterruptHandler) Option     // sets Interrupts.Handler (ctx-bearing)
func WithDeferredInterrupts() Option                     // sets Interrupts.Deferred
```

`WithTools` changes meaning: it took bare `coretools.Tool` values
(appended after the builtins) and now takes `ToolDecl`s. This is a
deliberate v0.2 break (see Compatibility) — bare tools migrate to
`HostTool(t, cat)`. `WithoutBuiltinTools()` /
`WithBuiltinTools(...)` from the earlier draft are dropped: the flat list
expresses all three (nil = whole layer; `Use(names...)` = exactly those;
`UseBuiltin(except...)` = layer minus the exceptions).

Naming note: this unifies the three hosts' proposals — Sentia's
`WithToolSet`/`WithoutBuiltinTools`, Corpit's `WithToolRegistry`/
`WithToolAllowlist`, kbcli's `NewRegistryWithTools`/`DisableDefaultTools`.
"Builtin" is the engine's own vocabulary (the tools it ships), so it is
allowed in the public API; host tools stay "host tools".

#### 1.4 Permission interactions

The decision chain already exists (`Agent.evalPermission`,
agent/approval.go): explicit rules → plan override → session grants →
mode arms (category-driven). This spec adds no new arm and no new
vocabulary — hosts enter the chain through the existing slots:

- **Category resolution order** (authoritative): registry override table →
  builtin static table → `CatShell`. Fail-closed for unknowns is unchanged.
- **Declared categories drive the mode arms as usual.** kbcli's `kb_search`
  declared `CatRead` is read-only, so `default` mode passes it without a
  prompt (readOnly tools and `CatMeta` are the safe arms today) and
  `readOnly` mode passes it too. No new mechanism: the category is the
  engine's own language for what a tool does.
- **Host rules** (`permissions.Rules` via `WithPermissionRules` / the
  spec's `Permission.Rules`): the same allow/deny/ask rule strings the
  settings plane loads (`"Bash(git *)"`, exact names, anchored regex),
  injected ahead of the settings rules in the explicit-rules layer. This
  is the answer for host write-category tools whose access control the
  host already enforces internally (Sentia's RBAC'd tools): an
  `Allow("corpit_*")` rule resolves without a prompt, in every mode where
  explicit rules apply today. Deny/ask rules from the host work the same
  way — the host can tighten, not only loosen.
- Session grants, plan override, and the mode arms keep their current
  precedence exactly; see `evalPermission` for the authoritative order.
- Headless default (no interrupt handler) unchanged: everything the chain
  does not allow is denied.

### 2. AgentSpec — the declarative agent syntax

`AgentSpec` is the single declarative source of truth for one assembled
agent. Functional options compile into it; both entries produce identical
assemblies.

```go
// engine/spec.go

// ModelSpec names the model: provider strings + key/URL, or a host-owned
// ChatModel instance (provider strings then only label prompts).
type ModelSpec struct {
    Name          string
    Provider      string
    APIKey        string
    BaseURL       string
    FallbackModel string
    Model         language.ChatModel // wins over the strings
}

// ToolDecl is one entry of the assembled tool list. Exactly one of the
// three forms is valid (assembly validates and returns ErrInvalidToolDecl
// otherwise); list order is assembly order:
//   - a whole-layer reference: only via UseBuiltin (BuiltinName "*", with
//     Omit carrying the exclusions — hosts do not hand-write this form)
//   - a named builtin: BuiltinName set (resolved against the default
//     layer; unknown name errors and names BuiltinNames())
//   - a host tool: Tool set, Category required (zero Category errors)
type ToolDecl struct {
    BuiltinName string              // "", "*", or a default-layer name
    Omit        []string            // only with "*": layer minus these names
    Tool        coretools.Tool      // host tool implementing the tool interface
    Category    tools.Category      // required with Tool; ignored otherwise
}

// UseBuiltin returns the whole default layer as one list entry, minus the
// named exceptions — the Omit knob (the agentbuild-appended Task-family
// and goal/cron tools are addressable here too).
func UseBuiltin(except ...string) ToolDecl

// Use expands builtin names into list entries.
func Use(names ...string) []ToolDecl

// HostTool wraps a host tool with its permission category.
func HostTool(t coretools.Tool, cat tools.Category) ToolDecl

var ErrInvalidToolDecl = errors.New("engine: invalid tool declaration")

// BuiltinNames lists the default layer's tool names (discovery for Use /
// UseBuiltin exclusions — no host needs to guess).
// In package tools: func BuiltinNames() []string

// Tools is the flat composition: nil (field omitted) keeps the CLI
// posture (the whole default layer + the integration layer); a non-nil
// empty list assembles an agent with no tools; otherwise exactly the
// listed entries, in order.
Tools []ToolDecl

// ToolRegistry, when set, is the assembled registry verbatim — full host
// ownership, Tools is ignored, and the ENGINE owns Close (documented
// lifecycle transfer). (Corpit's escape hatch.)
ToolRegistry *tools.Registry

// SystemPrompt supplies the system prompt for each turn. This is the
// prompt interface hosts implement; the engine ships implementations:
// DefaultPrompt (the harness build, ws+model-cached), StaticPrompt (fixed
// text), AppendTo (combinator). Host implementations are called once per
// turn and are never cached.
type SystemPrompt interface {
    ForTurn(ctx context.Context, req PromptRequest) string
}

// PromptRequest carries what the prompt may branch on.
type PromptRequest struct {
    Workdir string
    Model   string
    Turn    int // ordinal of the turn within the session, 1-based
}

type DefaultPrompt struct{}                   // engine build (sysFor), cached per ws+model
func StaticPrompt(text string) SystemPrompt    // verbatim, no harness banner
func AppendTo(base SystemPrompt, extra string) SystemPrompt // base + "\n\n" + extra

// PermissionSpec is the mode, host rules, and the command policy —
// exactly the three knobs the permission chain consumes (§1.4). Mode is
// config.Mode* re-exported (ModeDefault, ModeAcceptEdits, …) — no new
// mode vocabulary.
type PermissionSpec struct {
    Mode          config.PermissionMode
    Rules         permissions.Rules // host allow/deny/ask rules, ahead of settings rules
    AllowCommands []string
    DenyCommands  []string
}

// LimitsSpec is the run-limit family the engine already knows — turn
// count, recursion, and the output-token budget (runner.TokenBudget)
// — plus the time-based controls (§6.1). These are run limits and
// abnormal-run disposal, NOT a budget: there is deliberately no cost
// cap (see Non-goals).
type LimitsSpec struct {
    MaxTurns          int           // 0 = the engine's default cap (today's MaxTurns zero value)
    MaxToolRounds     int           // model-call rounds (§6.4); 0 = uncapped
    OutputTokenBudget int           // runner.TokenBudget, now exposed; 0 = uncapped. NOT Options.MaxTokens (per-call limit)
    WallClock         time.Duration // hard age of one turn; 0 = uncapped
    IdleTimeout       time.Duration // quiet-time cutoff (no delta/tool/message); 0 = uncapped
    GracePeriod       time.Duration // wind-down for in-flight tools after a limit fires or CancelTurn; 0 = immediate cancel (today's behavior)
}

// InterruptHandler answers one pause, with the turn's ctx (cancellation
// observable). The same named type is used at the assembly level and per
// turn — one contract (http.HandlerFunc precedent). Existing
// Options.OnInterrupt migrates to it.
type InterruptHandler func(ctx context.Context, i Interrupt) (any, error)

// InterruptSpec selects the pause posture. Exactly one of Handler /
// Deferred is set (validated): Handler resolves synchronously; Deferred
// parks the turn and waits for Session.Resume (§5.3) — the host
// implements nothing.
type InterruptSpec struct {
    Handler  InterruptHandler
    Deferred bool
}

// MemorySpec: nil Engine = the embedded in-memory default; Disabled
// replaces WithoutMemory.
type MemorySpec struct {
    Engine   memory.Engine
    Disabled bool
}

// StorageSpec: nil Saver = the in-process MemorySaver (today's default).
type StorageSpec struct {
    Saver lgcheckpoint.Saver
}

// LogSpec mirrors today's Options.LogOutput/LogLevel.
type LogSpec struct {
    Output io.Writer // nil = silent
    Level  string    // "" = "error"
}

type AgentSpec struct {
    Name       string        // labels telemetry, approval cards, logs
    Model      ModelSpec
    Prompt     SystemPrompt  // nil = DefaultPrompt (CLI posture)
    Tools      []ToolDecl    // nil = UseBuiltin (CLI posture); see above
    ToolRegistry *tools.Registry // optional full ownership; Tools ignored
    Permission PermissionSpec
    Limits     LimitsSpec
    Workdir    string
    Sandbox    string
    MCPServers []MCPServerSpec // §6.2
    Memory     MemorySpec
    Storage    StorageSpec
    Interrupts InterruptSpec   // handler | deferred (§5.3)
    Logging    LogSpec
}
```

No new constructors. Spec users call the existing entries with the
one-way bridge:

```go
e, err := engine.New(ctx, spec.Compile()...)
s, err := engine.NewSession(ctx, spec.Compile()...)
```

`AgentSpec.Compile() []Option` is exported so hosts can mix: a spec plus
spot options. To keep the two vocabularies from drifting, `Options` does
NOT re-declare these fields — it embeds the grouped structs verbatim
(`Model ModelSpec; Permission PermissionSpec; Limits LimitsSpec; Memory
MemorySpec; Storage StorageSpec; Logging LogSpec; Interrupts
InterruptSpec`), and the With* constructors set fields on those. One
definition, two syntaxes (see Compatibility).

### 3. Prompt plane

The prompt is an interface instance, not a strategy enum. The agent's
system prompt resolves per turn through `SystemPrompt.ForTurn` (§2):

- `DefaultPrompt` (nil, the zero value): today's build — `sysFor(ws,
  model)` with its ws+model cache, harness banner, skill preamble. CLI
  posture unchanged.
- `StaticPrompt(text)`: verbatim — no harness banner, no skill preamble,
  no style wrapper, no cache. Corpit's per-agent full prompt.
- `AppendTo(base, extra)`: combinator preserving today's
  `WithSystemPrompt` semantics (default build + appended text) for hosts
  that want the harness prompt plus a preamble.
- Host implementations: called once per turn with the real run ctx, never
  cached (kbcli's per-request evidence prompts — the ctx carries whatever
  the host put there for the turn; per-user/per-locale branching reads it
  from the instance's own state, Sentia's `agentSystemPrompt(u)` shape).

Contract guards:

- Only `DefaultPrompt` is cached; every other implementation is invoked
  per turn. Documented on the interface.
- When a non-default prompt is set, `SetSystemPrompt`-style mid-run
  mutation is inert (`ForTurn` is consulted every turn regardless).
- Per-turn prompt inputs (kbcli's run-scoped basis) travel on the turn's
  ctx — the same ctx `ForTurn` receives; no new prompt-specific plumbing.

Option sugar: `WithSystemPromptFrom(p SystemPrompt)`; `WithSystemPrompt(string)`
keeps its current meaning (compiles to `AppendTo(DefaultPrompt{}, s)`) —
the two names are deliberately distinct because their semantics differ
(interface override vs append).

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
    BlockType BlockType `json:"block_type"` // BlockText | BlockThinking | BlockToolCall (typed constants)
    RunID     string `json:"run_id"`     // model-call ordinal within the turn
}

type Event struct {
    Type    EventType
    Message *Message
    Result  *Result
    Delta   *Delta
    Tool    *ToolEvent   // §4.3
    Custom  *CustomEvent // §4.4
    Interrupt *Interrupt // EventInterrupt payload (deferred-mode pause view)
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
    DurationMS int64       `json:"duration_ms"`        // end (matches Span.DurationMS)
}
```

Emitted at the tool-node guard (Before/After decision points) — the same
sites the CLI's TUI feeds from. `tool_end.denied` covers permission
refusals (kbcli's citation ledger) and `Err` covers tool failures. Ordered
with the stream, caller goroutine.

No Go-callback twin: hosts that need tool landing in Go implement
`EventPlugin` (tool results are message events; §6.5) or `ToolGuard`
(when a decision is also needed) — the existing capability channels, per
this spec's own rule that behavior callbacks join the plugin pattern.

#### 4.4 Custom channel and event sink

Host tools push events onto the turn's stream through a context-scoped
sink:

```go
// engine/eventsink.go
func WithEventSink(ctx context.Context, sink EventSink) context.Context
func EventSinkFrom(ctx context.Context) EventSink

type EventSink interface {
    // Emit marshals data into a CustomEvent on the turn's stream.
    // Errors are sentinels: ErrNoEventSink (no sink in ctx — callers
    // typically ignore this one), ErrReservedEventType. (IMPLEMENTED
    // without the ctx param — the ctx is how the sink is obtained;
    // carrying it again is dead weight.)
    Emit(typ string, data any) error
}

type CustomEvent struct {
    Type string          `json:"type"` // host-chosen, non-reserved
    Data json.RawMessage `json:"data"`
}

var ErrNoEventSink = errors.New("engine: no event sink in context")
var ErrReservedEventType = errors.New("engine: reserved event type")
```

Reserved types (the `EventType` constants) are rejected at `Emit`. The
engine injects the turn-scoped sink into the tool-invocation context;
`pluginrt`-style plumbing is unnecessary for hosts. Direction note: the
sink is a ctx service the ENGINE provides and hosts CONSUME from inside
their tools (same pattern as `runexec.RunExecutorFrom`) — nothing for
the host to implement.

### 5. Session plane

#### 5.1 Turn options

```go
func (s *Session) Ask(ctx context.Context, prompt string, opts ...TurnOption) (<-chan Event, error)

func WithTurnInterruptHandler(h InterruptHandler) TurnOption // the named type (§2), ctx-bearing
func WithTurnRetryObserver(f func(ctx context.Context, attempt int, err error)) TurnOption
```

Variadic keeps the existing two-arg calls source-compatible. Turn options
override assembly-time settings for exactly one turn. `Interrupt` stays a
pure value — the ctx arrives as the handler's first argument (the turn's
run ctx). kbcli's run-scoped prompt inputs need no turn option: they ride
the turn ctx into `SystemPrompt.ForTurn`, or `RunWithMessages` supplies
the whole message slice (§5.4).

#### 5.2 CancelTurn and thread identity

```go
func (s *Session) CancelTurn()          // cancels the in-flight turn; no session-end hooks; session reusable
func (s *Session) ID() string           // stable thread ID (checkpoint key)
func (s *Session) Transcript() []Message
```

`CancelTurn` flushes a best-effort `EventResult` (subtype `cancelled`,
today's cancellation path) and leaves the session open for the next `Ask`.
`ID` connects the two identity planes explicitly: the session pins its
runner's thread ID (`runner.WithThreadID`) to its own ID at creation, so
checkpoint state and rehydration (§5.3) key on one stable identity.

#### 5.3 Deferred interrupts (cross-restart confirmation)

```go
// InterruptSpec lives in §2 (Handler InterruptHandler | Deferred bool,
// validated mutually exclusive — one named contract at both levels).

func WithDeferredInterrupts() Option

func (s *Session) PendingInterrupts() []Interrupt
func (s *Session) Resume(ctx context.Context, answers ...CardAnswer) (<-chan Event, error)
```

Deferred mode: the turn goroutine parks on an internal channel instead of
calling a handler. The event stream carries `EventInterrupt` with the full
card view (already serializable — `Interrupt` is a value type with an NS
key), then stays open. `Resume` validates the answers against pending NS
keys, translates them (existing `translateAnswer` path), and continues the
run.

Restart recovery (IMPLEMENTED 2026-12-10, the checkpoint seam):
`PendingInterrupts()` falls back to the thread's latest paused checkpoint
(`Agent.Graph().GetState` → `StateSnapshot.Interrupts` → `PauseCards`) when
no live turn is parked — a fresh session pinned onto the thread
(`WithThreadID` + the shared durable saver) sees the pause the prior
process left behind. `ResumeFromCheckpoint(ctx, answers...)` then drives
the continuation through the full turn machinery (runner `RunResumed`:
Run's loop with `ResumeStream` as the entry — every event lane is the Ask
stream's; under the deferred posture a re-pause parks again). One fork
quirk is papered over in `resumeTurn`: the FIRST resume against a pause
checkpointed by another graph instance re-raises the pause once (the
interrupt site's resume queue is empty on a cold instance; the re-executed
node stops AT the pause point, so the warm-up attempt has no side
effects) — tracked as fork issue ProjAnvil/langchain-golang#3 with the repro evidence. Sentia's
`confirmation_request` card is `EventInterrupt` on the wire.

#### 5.4 History ownership

```go
func WithTranscript(msgs []Message) Option // seed history (kbcli/Corpit import)
func WithStatelessTurns() Option           // each turn sees only its own prompt; s.history never accumulates
func RunWithMessages(ctx context.Context, msgs []InputMessage, opts ...Option) (*Session, error)

// InputMessage re-exports the core message type (types.go alias policy —
// every signature type reachable through this package).
type InputMessage = messages.Message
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

#### 6.1 Run limits and abnormal-run disposal (LimitsSpec, §2)

One family, matching what the engine already enforces: `MaxTurns` and the
recursion limit exist today; `runner.TokenBudget` (runner.go:50) exists
but is not exposed. The additions:

- `OutputTokens`: exposes `runner.TokenBudget` verbatim — the turn's
  cumulative output-token cap, checked after each model call by the
  existing budget tracker.
- `WallClock`: a deadline on the whole turn, started at the first model
  call, enforced by a watchdog in the runner loop (checked between graph
  supersteps — no goroutine surgery).
- `IdleTimeout`: a quiet-time cutoff reset by every streamed item (delta,
  tool start/end, message); fires when the run produces nothing for the
  window. This is the runaway/hung-run detector, not a resource budget.
- `GracePeriod`: RULED during implementation (2026-12-10): NO separate
  field ships — the executor layer already runs grace-then-escalate on
  cancellation (SIGTERM, KillGrace=2s, then SIGKILL; platform/executor),
  which IS the wind-down window for in-flight tools under CancelTurn and
  limit firings. A second, overlapping knob would promise control it does
  not have over that pipeline.

Every limit firing produces `EventResult{Subtype: "<limit>_exceeded"
("wallclock_exceeded", "idle_timeout", "token_budget_exceeded", …),
IsError: true}` with the partial transcript already streamed — the host
always has what was produced before the disposal.

Option sugar: `WithMaxTurns` (exists), `WithMaxToolRounds`,
`WithOutputTokenBudget`, `WithWallClockTimeout`, `WithIdleTimeout`,
`WithCancelGrace`.

#### 6.2 Structured MCP specs

```go
type MCPServerSpec struct {
    Name      string
    Transport MCPTransport      // MCPStdio | MCPSSe | MCPHTTP (typed constants)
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
  compiled to the recursion limit as `n * SuperstepsPerRound` where
  `SuperstepsPerRound` is an exported, documented constant (default 4,
  the graph's model→tools→hooks superstep pattern — no hidden factor);
  `GraphRecursionError` maps to `Result.Subtype = "max_rounds_reached"`
  with `IsError: true` (RULED 2026-12-09: a rounds cap is an error
  result — today's `GraphRecursionError` posture; kbcli's `LimitReached`
  branches on the subtype, not on IsError).
- `Result.Retryable bool` + wire field: set when the failure was a stream
  infrastructure error (kbcli's RetryStream fallback gate).
- Tool-call dedup: RULED 2026-12-09 (survey of Claude Code, Codex
  (codex-rs turn loop), LangGraph ToolNode, OpenCode): NO mainstream
  harness dedupes identical intra-message calls — every call executes
  (Codex even runs duplicate IDs in parallel, native-v2 test; LangGraph
  rejects duplicate tool_call_ids at the API boundary, issue #4397;
  Claude Code has no built-in detection — open issues #59318/#35166 ask
  for it; the official levers are hooks + maxTurns). woca's tools node
  likewise executes every call. The kbcli need is already expressible on
  the existing face: a `ToolGuard` that denies duplicate calls with
  `ToolFeedback` satisfies the protocol (every tool_call_id still gets a
  result) — dedup-by-deny, no new middleware seam. NO
  `WithToolCallMiddleware` ships.

#### 6.5 Go-level harness callbacks (Corpit) — as plugin capabilities

The plugin plane already discovers capabilities by interface
(`toolGuardsOf` / `modelHooksOf` / `modelWrappersOf`, engine/plugin.go):
one `WithPlugins` entry, capabilities opted in by implementation. The Go
callbacks join that pattern instead of sprouting per-callback options:

```go
// StopGate is a Go twin of the Stop hook: ValidateStop returns "" to let
// the run end, or a block reason fed back to the model for one more
// round (Corpit's ValidateTaskArtifacts).
type StopGate interface {
    Plugin
    ValidateStop(ctx context.Context) string
}

// CompactInjector injects context at compaction time (Corpit's
// WorkspaceConstraintText re-injection at PreCompact).
type CompactInjector interface {
    Plugin
    CompactContext(ctx context.Context) string
}
```

What Corpit asked for that needs NO new surface:

- `ObserveToolLanding` (PostToolUse audit) → `EventPlugin.Observe` with
  `RunEventMessage` (tool results are message events), or a `ToolGuard`'s
  post leg when a decision is also needed.
- `SetRetryCallback` → a `ModelWrapper` or `ModelHook` (call-level
  capability, already the documented home for retries).
- Tool start/end events (§4.3) flow to `EventPlugin`s too, so one plugin
  serves both the stream and the audit lane.

#### 6.6 One-shot completion

```go
func Complete(ctx context.Context, system, user string, opts ...Option) (string, error)
```

Builds only the model (Options' model fields or `ChatModel`), invokes
once, returns text. No graph, tools, hooks, permissions, memory, or
checkpointing. kbcli's condense/translate/rerank lane.

### 7. Compatibility

- Zero-value `Options` keeps today's semantics; every grouped struct's
  zero value means "CLI posture" (nil Prompt, nil Tools, nil Rules, zero
  Limits).
- **Deliberate breaks (v0.2, pre-1.0, the three known hosts migrate with
  this spec):**
  - `WithTools` changes from `(...coretools.Tool)` (append-after-builtins)
    to `(...ToolDecl)` (the whole assembled list); bare tools migrate to
    `HostTool(t, cat)`.
  - `Options.ExtraTools` is REMOVED — one tool slot (`Tools`), plus the
    `ToolRegistry` escape hatch.
  - `Options` embeds the grouped structs: `PermissionMode`,
    `AllowCommands`/`DenyCommands`, `MaxTurns`, `OnInterrupt`,
    `DisableMemory`/`MemoryEngine`, `CheckpointSaver`, `LogOutput`/
    `LogLevel` fold into `Permission`, `Limits`, `Interrupts`, `Memory`,
    `Storage`, `Logging` (old setters keep working as sugar; the raw
    fields move).
- `CategoryOf` package function stays; permission call sites migrate
  internally (no public break).
- Wire: the existing three event lines are byte-compatible; new event
  types are additive. Hosts parsing strictly (eval harness) ignore
  unknown types already.
- CLI/serve/bridge binaries compile and behave identically; the
  `NewRegistry*` family keeps current signatures. No new constructors —
  spec users go through `New`/`NewSession` with `spec.Compile()` (the
  draft's `NewEngine`/`StartSession` are dropped).
- Pre-existing doc bug fixed in passing: event.go's package comment says
  "Package sdk" — corrected to engine.

## Testing

- Registry: `NewEmptyRegistry` (no builtins), `NewRegistryWithBuiltins`
  (subset; unknown-name error lists `BuiltinNames()`), `RegisterCategorized`
  + `Registry.CategoryOf` precedence chain, `Unregister`.
- Tool composition: `UseBuiltin()` = whole layer; `UseBuiltin("Bash")`
  subtracts; `Use(names...)` = exactly those; `HostTool` requires a
  category; `ErrInvalidToolDecl` on empty/XOR violations; nil vs empty
  `Tools` (CLI posture vs no tools).
- `InterruptSpec` validation: Handler XOR Deferred; `InterruptHandler`
  observes cancellation (ctx done mid-pause) at both levels.
- Permission matrix: category × mode × host rules (declared `CatRead`
  host tool passes default and readOnly; `Allow("host_tool")` rule passes
  without prompt; host deny rule wins over settings allow; plan override
  unchanged).
- Prompt: `DefaultPrompt` keeps the cached harness build;
  `StaticPrompt` output carries no harness banner; host `SystemPrompt`
  implementations called once per turn, uncached; `WithSystemPrompt`
  compiles to `AppendTo(DefaultPrompt{}, s)`.
- Tools: flat-list composition — `UseBuiltin` assembles the default
  layer; explicit names assemble exactly those (unknown name errors);
  host `ToolDecl` carries its category; nil Tools = `UseBuiltin`.
- Events: tap wrapper forwards deltas in order; assistant event follows
  its deltas; RunID bracketing; `WireJSON` shapes for all new types;
  reserved-type rejection in `EventSink`.
- Session: `CancelTurn` then `Ask` again; deferred interrupt → park →
  `EventInterrupt` → `Resume` (each card kind); restart rehydration
  (thread ID + transcript + pending interrupts from checkpoint);
  `WithStatelessTurns` (two asks, second sees only its prompt);
  `RunWithMessages` (host system message honored, engine insertion
  skipped).
- Limits: wall/idle/token-budget each firing mid-run with grace-period
  partial result; `<limit>_exceeded` subtypes; grace window lets an
  in-flight tool finish before the hard cancel.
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
5. Governance (§6) — limits, MCP specs, config root, plugin callbacks,
   Complete.

## Open questions

1. RESOLVED 2026-12-09 (maintainer ruling): `max_rounds_reached` IS an
   error result — `IsError: true` with the subtype carried for hosts that
   branch on it (kbcli keys `LimitReached` off the subtype string).
2. RESOLVED 2026-12-09 (survey): no middleware seam — mainstream harnesses
   execute every call; dedup-by-deny via ToolGuard covers kbcli (§6.4).
3. VERIFIED 2026-12-09 (fork v0.16.0 read; corrected against the Python
   baseline c4c42b99f6 — fork issue ProjAnvil/langchain-golang#2) —
   split verdict:
   - Anthropic path ✅: `partners/anthropic/stream.go` forwards
     `thinking_delta` per-chunk as `EventContentBlockDelta` with a
     `messages.NonStandardContentBlock{Type: "reasoning-delta"}` — the
     wrapper tap sees incremental reasoning as it streams. Route A works
     today for Anthropic-protocol providers.
   - Generic OpenAI chat-completions path: reasoning fields are dropped
     BY DESIGN — Python `ChatOpenAI` does the same (base.py:7-11 points
     DeepSeek/OpenRouter/vLLM at provider-specific packages). NOT a bug;
     do not add preservation there (invented behavior). Hosts wanting
     reasoning over the CC protocol must use the provider-specific path.
   - openaicompat/deepseek path ❌→fix in flight: the real gap
     (self-documented at providers.go:88-90). Fix mirrors ChatDeepSeek
     semantics (langchain_deepseek/chat_models.py:435-487):
     `additional_kwargs["reasoning_content"]` per-delta on stream chunks
     (`+=` merge aggregates the final text), non-stream on the message,
     OpenRouter `reasoning` spelling fallback at BOTH parse and
     conversion layers. Filed as fork issue #2. NOT reasoning-delta
     blocks or thinking blocks — those are langchain_anthropic semantics
     and must not be transplanted onto CC.
   - ModelHook buffering ✅: the node-level buffering sits ABOVE the
     model; a wrapper around the ChatModel observes the raw event stream
     before any hook merges it. No blocker.
   - ENGINE CONSEQUENCE (batch 3b): the delta tap consumes BOTH shapes
     and maps them to one event vocabulary — anthropic
     `reasoning-delta` blocks and CC per-delta
     `additional_kwargs["reasoning_content"]` both emit
     `EventReasoningDelta`.
4. `WithTranscript` seeding + checkpointer interaction: seeded history
   lives only in the session slice until the first turn checkpoints —
   acceptable, or persist the seed on open? Proposed: persist on open when
   a saver is configured (restart-visibility for Sentia).
