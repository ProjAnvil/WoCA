# woca embedding engine

Package `engine` is the public, in-process embedding engine for the woca agent harness.
An `Engine` is assembled once from its parts — model, tools, hooks, skills, MCP
servers, permissions, memory, storage — and runs any number of conversations
(`Session`) over that one assembly. Embedding `engine` in your own Go program is
equivalent to running the `woca` CLI in-process, without the subprocess.

## 中文说明 / Chinese overview

`engine` 是 woca agent harness 的公开进程内嵌入引擎。一个 `Engine`
从各部件（模型、工具、钩子、技能、MCP 服务、权限、记忆、存储）装配一次，
随后在同一个装配上运行任意数量的会话（`Session`）。在自己的 Go 程序里嵌入
`engine` 等价于在进程内运行 `woca` CLI，不启动子进程。

- **模型契约是显式的**：不设默认厂商、不按模型名推断厂商。要么写全
  `WithProvider` + `WithModel`，要么安装一个罐装姿态
  （`WithModelSpec(engine.DefaultAnthropic)` / `engine.DefaultOpenAI`）再补
  API key。厂商网关（GLM、DeepSeek 等）走标准 provider 加 `--base-url`
  （例如 openai + `https://api.deepseek.com`）。
- **事件流**：每轮 `Ask` 返回事件通道，以恰好一个 `EventResult` 收尾；工具
  生命周期（`tool_start`/`tool_end`）、自定义事件（`EventSink`）、令牌增量
  （`model_delta`/`reasoning_delta`，经 `WithStreamDeltas()`）都在同一条流上。
- **会话面**：`CancelTurn`、稳定线程标识 `ID()`、`Transcript()` 往返、
  无状态轮（`WithStatelessTurns`）、`RunWithMessages`，以及跨重启的延迟中
  断应答（`WithDeferredInterrupts` → `PendingInterrupts` → `ResumeFromCheckpoint`）。
- 官方电池在 `partners` 模块：SQLite/Postgres 检查点存储与 LadyM 记忆引擎
  （见 `partners/README.md`）。


```go
import "github.com/projanvil/woca/engine"
```

## Engine, session, turn

The engine owns the parts; a session owns a transcript; a turn is one Ask.

```go
eng, err := engine.New(ctx,
	engine.WithProvider("anthropic"),
	engine.WithModel("claude-sonnet-4-5"),
	engine.WithAPIKey(key),
)
if err != nil { panic(err) }
defer eng.Close() // releases the assembly, exactly once

s, err := eng.Session(ctx) // a conversation on the shared parts
if err != nil { panic(err) }
defer s.Close()

for _, q := range []string{"read the Makefile", "what did it say?"} {
	evs, err := s.Ask(ctx, q) // one turn, one event stream
	if err != nil { panic(err) }
	for ev := range evs {
		switch ev.Type {
		case engine.EventAssistant:
			fmt.Println("assistant:", ev.Message.Content)
		case engine.EventResult:
			fmt.Println(q, "->", ev.Result.Text)
		}
	}
}
```

- `engine.New` assembles once. Opening sessions is cheap; they share the
  engine's parts. Concurrent sessions are safe (the serve form runs the same
  posture). Session transcripts are independent.
- `Session.Close` ends that conversation (cancels an in-flight turn, runs the
  session-end hooks); `Engine.Close` releases the assembly. `NewSession` and
  `Query` build a dedicated engine for one conversation — their `Close`
  releases both, and a completed `Query` releases it even without `Close`.
- The event stream of each turn ends with exactly one `EventResult`, then
  closes. Drain it (or `Close`) so the run goroutine does not leak. Only one
  turn may stream per session: a second `Ask` while one is in flight returns
  `ErrAskInProgress`; after `Close` it returns `ErrSessionClosed`.

`Query(ctx, prompt, opts...)` remains as the one-shot convenience — a fresh
engine, one session, one turn. Repeated queries should share an `Engine`.

## Host-supplied parts

The embedding core carries interfaces only (no LadyM, sqlite, pgx, or
prometheus in its import closure). A host supplies its own implementations,
or omits them and runs the none posture:

```go
eng, err := engine.New(ctx,
	engine.WithChatModel(m),            // a language.ChatModel verbatim
	engine.WithTools(hostTools...),     // ToolDecls: HostTool(t, tools.CatRead) each
	engine.WithSettingsStore(mySource), // implements settings.Source
	engine.WithMemoryEngine(myMemory),  // implements memory.Engine
	engine.WithCheckpointSaver(saver),  // an lgcheckpoint.Saver
)
```

Without a settings store the engine runs the none posture: defaults, no
secrets, no persisted settings (the woca binaries link their default
assembly — wocadb settings, the LadyM memory engine, sqlite/postgres
checkpoint savers — hosts never do unless they want to).

### Partners: official batteries

The official adaptations of third-party technologies ship as sibling
packages — import the ones you want, pay only those dependencies (the
engine core never imports them):

```go
import (
	"github.com/projanvil/woca/partners/sqlite"   // +5.9 MB
	"github.com/projanvil/woca/partners/postgres" // +~4 MB
	"github.com/projanvil/woca/partners/ladym"    // +23.8 MB
)

saver, _ := sqlite.Saver("/var/lib/myapp/checkpoints")
mem, _ := ladym.Engine(ladym.EngineConfig{DBPath: "/var/lib/myapp/mem.db", DefaultWorkspace: "/"})

eng, _ := engine.New(ctx,
	engine.WithCheckpointSaver(saver),
	engine.WithMemoryEngine(mem),
)
```

`postgres.Saver(ctx, dsn)` applies the saver's migrations and keeps its
tables in the dedicated lgcp schema; `ladym.Remote(ladym.RemoteConfig{...})`
builds the LadyM service client instead of the embedded engine. The woca
binaries themselves run on these same packages (one implementation).

### Built-in defaults

Every part that can be has a process-internal, zero-dependency default —
an engine built from nothing but a model still runs fully:

| Part | Default when not supplied |
|---|---|
| settings | the none posture (`settings.None`: defaults, no secrets, nothing persisted) |
| memory engine | `memory.InMemory` — facts and episodes for the process lifetime, keyword-scored recall, duplicate-gated (`WithoutMemory()` opts out) |
| checkpoint saver | `lgcheckpoint.NewMemorySaver()` — in-process, resumed only within the process |
| model | none — supply provider strings or `WithChatModel` |

`Engine.MemoryEngineDescription()` reports the wired memory engine (""
when off). The memory surface is exactly one part, `memory.Engine` — layer
names and the distillation model are the implementation's own vocabulary
(InMemory uses "fact"/"episode").

## Options

The model choice is explicit — no default provider, no model-name
inference. `WithModelSpec(engine.DefaultAnthropic)` (or `DefaultOpenAI`)
installs the canned posture; naming `WithProvider` + `WithModel` is the
fully explicit form. Zero-value options with only an API key fail
assembly with a pointer at the presets.

Assembly options map to the equivalent `woca` CLI flags (same semantics as
`woca -p ...`):

| Option | Options field | CLI flag |
|---|---|---|
| `WithModelSpec(ModelSpec)` | `Model` — a whole preset (`engine.DefaultAnthropic`, `engine.DefaultOpenAI`) or an explicit provider × model × base-url × key combination | — |
| `WithModel(string)` | `Model.Name` | `--model` |
| `WithProvider(string)` | `Model.Provider` (anthropic \| openai) — explicit; vendor gateways ride a standard provider plus `WithBaseURL` | `--provider` |
| `WithAPIKey(string)` | `Model.APIKey` | `--api-key` |
| `WithBaseURL(string)` | `Model.BaseURL` | `--base-url` |
| `WithChatModel(language.ChatModel)` | `Model.Model` (used verbatim; provider strings then only label prompts and build the fallback) | — |
| `WithWorkdir(string)` | `Workdir` | `--workdir` |
| `WithSystemPrompt(string)` | appends to the harness prompt (`AppendTo(DefaultPrompt{}, s)`) | `--system-prompt` |
| `WithSystemPromptFrom(SystemPrompt)` | `Prompt` — the interface seam: `StaticPrompt(text)` replaces the prompt verbatim (no harness banner, no cache); host implementations run per turn | — |
| `WithPermissionMode(string)` | `Permission.Mode` (default \| acceptEdits \| bypassPermissions \| readOnly \| plan) | `--permission-mode` |
| `WithPermissionRules(permissions.Rules)` | `Permission.Rules` — host allow/deny/ask rules ahead of the settings rules | — |
| `WithMaxTurns(int)` | `Limits.MaxTurns` | `--max-turns` |
| `WithMaxToolRounds(int)` | `Limits.MaxToolRounds` (rounds × `SuperstepsPerRound` = recursion limit; exceeding = error result subtype `max_rounds_reached`) | — |
| `WithOutputTokenBudget(int)` | `Limits.OutputTokenBudget` (the turn's cumulative output cap) | — |
| `WithWallClockTimeout(time.Duration)` | `Limits.WallClock` (subtype `wallclock_exceeded`) | — |
| `WithIdleTimeout(time.Duration)` | `Limits.IdleTimeout` (subtype `idle_timeout`) | — |
| `WithMaxTokens(int)` | `MaxTokens` | `--max-tokens` |
| `WithThinkingBudget(int)` | `ThinkingBudget` | `--thinking-budget` |
| `WithTemperature(float64)` | `Temperature` | `--temperature` |
| `WithMCPServers(...string)` | `MCPServers` (name=command or name=http(s)://endpoint) | `--mcp` |
| `WithMCPServerSpecs(...agentbuild.MCPServerSpec)` | `MCPServerSpecs` — structured: transport (stdio\|http\|sse — sse is the deprecated 2024-11-05 binding, spoken by a real SSE client, no auto-sniffing), command/args/env or url/headers, `Optional` (a failed connect is skipped with a warning instead of failing the build), `ConnectTimeout` (bounds the boot-time era-probe/handshake + tools/list; zero = the caller's deadline). Specs dial in parallel; the assembly owns the clients and `Engine.Close` releases them. The MCP client speaks the stateless 2026-07-28 revision (per-request `_meta`, `server/discover` era probe, required HTTP headers) and falls back to the 2024-11-05 initialize handshake against older servers | — |
| `WithAllowCommands(...string)` | `Permission.AllowCommands` | `--allow-command` |
| `WithDenyCommands(...string)` | `Permission.DenyCommands` | `--deny-command` |
| `WithFallbackModel(string)` | `Model.FallbackModel` | `--fallback-model` |
| `WithCheckpointDir(string)` | `CheckpointDir` | `--checkpoint-dir` |
| `WithTools(...ToolDecl)` | `Tools` — the flat composition: builtin refs (`Use("Read")`), the whole layer (`UseBuiltin("Bash")` subtracts), the agent-built skills entry point (`Use("Skill")` — present only when skills load), host tools (`HostTool(t, cat)` with a declared permission category) | — |
| `WithoutBuiltinTools()` | `NoBuiltinTools` — a nil or empty `Tools` list compiles to the empty host-only registry instead of the CLI posture (the explicit opt-out for dynamic host tool lists) | — |
| `WithToolRegistry(*tools.Registry)` | `ToolRegistry` — the registry verbatim, full host ownership | — |
| `WithConfigRoot(dir)` | `ConfigRoot` — every host-level path derives from dir (OS home untouched; claudeenv imports off) | — |
| `WithoutHostImports()` | `NoHostImports` — no host-level layers at all, workdir-scoped only | — |
| `WithInterruptHandler(InterruptHandler)` | `Interrupts.Handler` (ctx-bearing) | — |
| `WithDeferredInterrupts()` | `Interrupts.Deferred` — pauses park for `PendingInterrupts()`/`Session.Resume` | — |
| `WithStatelessTurns()` | `Stateless` — each turn sees only its own prompt | — |
| `WithTranscript([]Message)` | seeds history from a prior `Session.Transcript()` export | — |
| `WithThreadID(string)` | `ThreadID` — rekey onto a prior session identity | — |
| `WithSettingsStore(settings.Source)` | `Settings` | — (see Host-supplied parts) |
| `WithMemoryEngine(memory.Engine)` | `Memory.Engine` | — (see Host-supplied parts) |
| `WithoutMemory()` | `Memory.Disabled` (turn the memory subsystem off — no in-memory default either) | — |
| `WithCheckpointSaver(lgcheckpoint.Saver)` | `CheckpointSaver` | — (see Host-supplied parts) |
| `WithAutoCompact(int)` | `AutoCompactThreshold` (pins the context-compaction threshold) | `--auto-compact <tokens>` |
| `WithoutAutoCompact()` | `AutoCompactDisabled` | `--auto-compact 0` |
| `WithInterruptHandler(func)` | `OnInterrupt` | — (no CLI equivalent) |
| `WithPlugins(...Plugin)` | `Plugins` | — (see Plugins below) |
| `WithTelemetry(...TelemetrySink)` | `Telemetry` | — (see Telemetry below) |
| `WithLogOutput(io.Writer)` / `WithLogLevel(string)` | `Logging.Output` / `Logging.Level` | — (silent by default) |
| `WithSandbox(endpoint, key)` | `Sandbox` / `SandboxAPIKey` | routes every process side effect through the remote sandbox executor |

The zero value is the CLI's default posture for auto-compaction too: the
threshold derives from the model's context window (80%), and a prompt-too-long
rejection still triggers reactive compaction when it is turned off.

## Host plane (v0.2)

The spec-batched surfaces (`docs/superpowers/specs/2026-12-09-engine-host-plane-design.md`):

- **Tool composition** — the flat `[]ToolDecl` list (see `WithTools` above);
  the assembled surface is exactly the list. `tools.BuiltinNames()` lists the
  default layer; `tools.NewRegistryWithBuiltins`/`NewEmptyRegistry` build
  subsets; `RegisterCategorized` declares a host tool's permission category
  (the mode arms honor it instead of the fail-closed CatShell default).
- **System prompt** — the `SystemPrompt` interface (`ForTurn(ctx,
  PromptRequest{Workdir, Model, Turn}) string`); `DefaultPrompt` (harness
  build, cached), `StaticPrompt` (verbatim), `AppendTo` (combinator). Host
  implementations run per turn, uncached.
- **Event lanes** — `tool_start`/`tool_end` lifecycle events (with `denied`
  and duration), `custom` events from host tools via
  `EventSinkFrom(ctx).Emit(...)`, `interrupt` views for the deferred
  posture, and — with `WithStreamDeltas()` — token-level
  `model_delta`/`reasoning_delta` events (a ModelWrapper tap at the
  ChatModel boundary, RunID per model call; the full assistant message
  still follows, with its thinking/text `content_blocks`); all on the
  same stream, all in `WireJSON`.
- **Session plane** — `Ask(ctx, prompt, ...TurnOption)`, `CancelTurn()`
  (subtype `cancelled`, session stays usable), `ID()` (stable thread
  identity), `Transcript()`/`WithTranscript` round-trip,
  `WithStatelessTurns`, `RunWithMessages` (the host's complete message
  slice), and the deferred interrupt cycle
  (`WithDeferredInterrupts` → `EventInterrupt` → `PendingInterrupts()` →
  `Resume(ctx, answers...)`).
- **Governance** — run limits (`WallClock`, `IdleTimeout`,
  `OutputTokenBudget`, `MaxToolRounds`; every firing is an error result with
  its subtype), structured `MCPServerSpec`s, config-root isolation, the Go
  gates (`StopGate`, `CompactInjector` plugin capabilities), and
  `Complete(ctx, system, user)` — one bare model invocation (model options
  only; every session-plane option is rejected by name, never silently
  ignored).
- **AgentSpec** — the declarative form of every option above:
  `engine.New(ctx, spec.Compile()...)`.

Cross-restart rehydration is in: `PendingInterrupts()` falls back to the
thread's paused checkpoint (a fresh session with `WithThreadID` + the
shared durable saver sees the prior process's pause), and
`ResumeFromCheckpoint(ctx, answers...)` drives the continuation through
the full turn machinery. (Delta streaming landed with fork v0.16.1 —
issue #2's reasoning surfacing — and the openai-provider branch opts into
it for deepseek/OpenRouter-class gateways.)

## Live smoke tests

`engine/test/smoke` exercises the engine against a **real** model — gated
behind the `live` build tag so it never runs in normal suites (it costs
tokens and needs a credential; without one it skips):

The fastest setup is the env template — copy, fill in one provider block,
run:

```bash
cp engine/test/smoke/.env.template engine/test/smoke/.env
$EDITOR engine/test/smoke/.env     # generic LIVE_* block or a per-provider block
make live-test
```

Variables already exported in your environment win over the file. Or skip
the file entirely:

```bash
ANTHROPIC_API_KEY=sk-... make live-test
LIVE_PROVIDER=deepseek DEEPSEEK_API_KEY=... make live-test
OPENAI_API_KEY=... LIVE_MODEL=gpt-4o LIVE_BASE_URL=https://gw.example.com make live-test
```

Nine proofs per run, each pinning a different engine surface:

- **Chat & usage** — a plain question returns with non-zero token usage.
- **Tool-calling round trip** — an instructed `echo <marker>`: the model
  decides to call Bash, the harness executes it, the marker flows back
  through the tool result into the final reply.
- **Host tool injection** (`WithTools`) — the model can only learn the
  secret by calling the injected function.
- **Multi-turn memory** — facts from turn one answer turn two on the same
  Session.
- **File plane** — Write then Read inside the workdir, content intact.
- **Parallel tool calls** — two independent echoes, both markers arrive.
- **Read-only permission gate** — a forced Write is denied by the gate,
  never by the model's goodwill; the file stays absent.
- **Event observer** (`WithPlugins`) — run_start / messages / run_end in
  order with consistent session and run identity.
- **MCP client** — a local stdio MCP server (testdata/mcpserver)
  contributes mcp_echo; the real model discovers and calls it. `LIVE_MODEL`,
`LIVE_BASE_URL`, `LIVE_PROVIDER`, and `LIVE_API_KEY` are the generic
block; the per-provider `<PROVIDER>_API_KEY` / `<PROVIDER>_BASE_URL` /
`<PROVIDER>_MODEL` variables follow the langchain-golang convention (the
provider is inferred from whichever `*_API_KEY` is set). The `.env` file
is gitignored — never commit real keys.

## Interrupts

Without an interrupt handler the engine matches the CLI's non-interactive
posture: permission requests are denied (`"n"`), `ask_user` questions get
empty answers, and plan approvals are rejected (`"n"`).

Set `WithInterruptHandler` to override. The handler receives an
`engine.Interrupt` (exactly one of `Permission` / `AskUser` / `Plan` set, per
`Kind`) and returns the graph resume value:

- `permission` and `plan_approval`: return `"y"` or `"n"`.
- `ask_user`: return `engine.AskUserAnswer{Answers: []string{...}}` — one answer
  per question, in question order.
- `subagent_permission`: a foreground subagent's permission pause, carrying
  the subagent name in `Subagent` and the inner request in `Permission`;
  answer with `"y"` or `"n"`. The default handler auto-denies it.

## Plugins

`WithPlugins` attaches processing plugins to the engine — the in-process
extension surface for embedding apps (the settings-file hooks stay available
for end users). Plugins are injected at assembly time and observe — or
transform — the run lifecycle in stream order:

```go
type auditPlugin struct{}

func (auditPlugin) Name() string { return "audit" }
func (auditPlugin) Observe(_ context.Context, ev engine.RunEvent) {
	switch ev.Kind {
	case engine.RunEventStart: // ev.Prompt, ev.SessionID, ev.RunID
	case engine.RunEventMessage: // ev.Message: assistant text/tool calls, tool results
	case engine.RunEventEnd: // ev.Result: the terminal envelope (usage, cost)
	}
}

eng, err := engine.New(ctx, engine.WithPlugins(auditPlugin{}))
```

`Observe` is called sequentially from the run goroutine — keep it fast or
dispatch internally. Every `RunEvent` carries the run's `SessionID`/`RunID`
so plugins can correlate with their own records.

`EventPlugin` is the observe-only capability (pure observers change
nothing). To filter, rewrite, or inject events, implement
`EventTransformer` instead — the chain runs before BOTH the `Observe`
fan-out and the `Events` channel, so every consumer reads one
post-transform fact:

```go
func (redactPlugin) Name() string { return "redact" }
func (redactPlugin) TransformEvent(_ context.Context, ev engine.RunEvent) []engine.RunEvent {
	if ev.Kind == engine.RunEventMessage && ev.Message != nil && len(ev.Message.Content) > 5 {
		c := *ev.Message
		c.Content = c.Content[:5] + "…"
		ev.Message = &c
	}
	return []engine.RunEvent{ev} // nil drops the event; several inject
}
```

A plugin may also implement the gating and transformation capabilities
(re-exported aliases of the harness types) in any combination:

```go
// Memory-style context injection (the pattern the built-in ladyM memory
// uses internally): attach retrieved context ahead of each model request.
type knowledgePlugin struct{ fetch func(prompt string) string }

func (knowledgePlugin) Name() string { return "knowledge" }
func (p knowledgePlugin) BeforeModel(_ context.Context, turn *engine.ModelTurn) engine.BeforeModelResult {
	return engine.BeforeModelResult{PrependContext: p.fetch(turn.Prompt)}
}
func (knowledgePlugin) AfterModel(_ context.Context, _ *engine.ModelTurn, r *engine.ModelReply) *engine.ModelReply {
	return nil // keep the reply unchanged
}

// Policy gate: deny dangerous tools, audit the rest.
type guardPlugin struct{}

func (guardPlugin) Name() string { return "guard" }
func (guardPlugin) BeforeTool(_ context.Context, call engine.ToolCallInfo) engine.ToolDecision {
	if call.Name == "Bash" {
		return engine.AskTool() // escalate to the permission interrupt
	}
	return engine.AllowTool()
}
func (guardPlugin) AfterTool(_ context.Context, call engine.ToolCallInfo, res engine.ToolResultInfo) engine.ToolPostDecision {
	return engine.ToolFeedback("audited")
}
```

Semantics worth knowing:

- **ToolGuard** — `BeforeTool` runs after the permission gate, before
  execution: `DenyTool(reason)` skips the call and feeds the reason to the
  model, `AskTool()` escalates to the permission interrupt (in the
  headless default posture that means denied — override with
  `WithInterruptHandler`). `AfterTool` feedback is appended to the tool
  result. Guards run before the settings-file hooks; any deny wins; and
  installing any guard disables speculative tool execution (no tool starts
  behind the guard's back).
- **ModelHook** — `BeforeModel` may `PrependContext` (request-scoped, a
  `<context>` block inserted after the system prompt; never persisted to
  the transcript) or return a `ModelReply` to skip the model call
  entirely. `AfterModel` may replace the reply's TEXT (tool calls survive;
  gate those with a ToolGuard). While any model hook is installed the
  model node buffers its stream (no live token streaming) so replacement
  stays consistent.
- **ModelWrapper** — `WrapModel(m engine.ChatModel) engine.ChatModel` wraps the
  model itself at assembly time and again on every tool rebind: the
  call-level capability for caching, retries, fan-out, or alternate
  backends (what the hooks cannot do — serving a cached reply without
  calling the model, for instance). Wrappers sit inside the chat-span
  decorator (a cache hit still records its Langfuse span; put
  `UsageMetadata` on synthesized replies), the first registered wrapper is
  the outermost, and implementations never need `BindTools` — the factory
  is re-applied after every bind.
- **EventTransformer** — `TransformEvent(ctx, ev) []RunEvent` rewrites,
  filters, or expands run events: return nil/empty to drop the event, the
  event unchanged to pass it through, or several to inject (every result
  proceeds to the next transformer in registration order, chained). The
  chain runs at the engine's dispatch sites BEFORE both the
  `EventPlugin.Observe` fan-out and the `Events` channel delivery — one
  post-transform fact source for every RunEvent consumer. Boundary: the
  `Events` channel's custom lane (host tools emitting through
  `EventSink`) and the delta lane never enter the seam — a custom event
  a host tool emits is delivered as-is, with no transformer in between.
  Fail-open: a panicking
  transformer is skipped and its input event passes through untransformed
  (the event stream is observability, not control — a broken transformer
  never kills the run). `EventPlugin` remains the observe-only capability
  for pure observers.

```go
type cachingPlugin struct{ cache map[string]messages.Message }

func (c *cachingPlugin) Name() string { return "cache" }
func (c *cachingPlugin) WrapModel(m engine.ChatModel) engine.ChatModel {
	return &cachingModel{ChatModel: m, cache: c.cache}
}
```

(The `engine.ChatModel` alias exposes the harness's model interface; the
wrapped types come from the same `langchain-golang` binding the engine uses.)

### Go lifecycle twins (shell-hook parity)

The 13-event shell-hook surface (`settings.json` `hooks`) has in-process Go
equivalents so an embedder can rewrite prompts or observe responses without
shelling out. Every family is a small opt-in capability: register the plugin
with `WithPlugins` and the engine extracts the capability views (the
`toolGuardsOf` pattern) — that is the primary registration path for all of
them. Hosts assembling the agent directly can also set the `agent.Config`
fields listed below.

| Event | Shell hook | Go twin | Registration |
| --- | --- | --- | --- |
| PreToolUse / PostToolUse | `PreToolUse` / `PostToolUse` | `ToolGuard` (`BeforeTool`/`AfterTool`) | `WithPlugins` → `Config.ToolGuards` |
| Stop | `Stop` | `StopGate` (`ValidateStop`; runs after the shell hooks) | `WithPlugins` → `Config.StopGates` |
| PreCompact | `PreCompact` | `CompactInjector` (`CompactContext`) | `WithPlugins` → `Config.CompactInjectors` |
| UserPromptSubmit | `UserPromptSubmit` | `PromptTransformer` (`TransformPrompt`) | `WithPlugins` (engine-side) |
| SessionStart / SessionEnd | `SessionStart` / `SessionEnd` | `SessionLifecycleObserver` (`SessionStarted`/`SessionEnded`) | `WithPlugins` (engine-side) |
| PostSampling | `PostSampling` | `agent.ResponseObserver` (`ObserveResponse`) | `WithPlugins` → `Config.ResponseObservers` |
| SubagentStart / SubagentStop | `SubagentStart` / `SubagentStop` | `agent.SubagentLifecycleObserver` (`SubagentStarted`/`SubagentStopped`) | `WithPlugins` → `Config.SubagentObservers` |
| Notification | `Notification` | `agent.NotificationObserver` (`Notified`) | `WithPlugins` → `Config.NotificationObservers` |
| PostCompact | `PostCompact` | — (shell-only) | — |
| PermissionRequest | `PermissionRequest` | — (see note) | — |

Semantics:

- **PromptTransformer** — `TransformPrompt(ctx, prompt) (string, error)` runs
  chained in registration order (each sees the previous one's output) BEFORE
  the shell `UserPromptSubmit` hook, so the hook's stdout is prepended to the
  already-transformed prompt and both compose. A transformer error fails the
  turn (an error result): the prompt never silently runs untransformed. Like
  its shell twin it is skipped on resume.
- **SessionLifecycleObserver** — `SessionStarted` fires once per session
  right after the shell `SessionStart` hooks; `SessionEnded` fires exactly
  once with the same reason string the shell hook receives
  (`"engine-session"` at Close, `"oneshot"` for the Query form).
- **ResponseObserver** — `ObserveResponse` fires per completed model
  response in a detached goroutine on a cancellation-stripped context, the
  same async posture as the shell `PostSampling` hook.
- **SubagentLifecycleObserver / NotificationObserver** — fire right after
  their shell twins at the same emission points (subagent spawn/finish,
  immediately before permission interrupts). Like the middleware stack,
  the agent-side observer families are inherited by subagents.
- Observer methods have no error return: a failing observer can never
  disturb the run it observes (the shell posture — observer output is
  informational and swallowed).

**PermissionRequest note:** there is deliberately no Go
`PermissionRequest` twin. The decision it makes (pre-allow / pre-deny a
tool call without asking the user) is already covered in-process by
`ToolGuard`'s ask arm — return `AskTool()` from `BeforeTool` and the call
escalates to the permission interrupt, whose handler the host owns
(`WithInterruptHandler`); return `DenyTool(reason)` to pre-deny.

## Telemetry

`WithTelemetry` installs custom span sinks for everything the harness
records — LLM calls (`gen_ai.request.model`, usage tokens), tool
invocations, skill loads:

```go
type mySink struct{}

func (mySink) Record(_ context.Context, sp engine.Span) {
	fmt.Println("span:", sp.Name, sp.Kind)
}

eng, err := engine.New(ctx, engine.WithTelemetry(mySink{}))
```

Sinks are process-wide and deduped by identity (the same sink may be
passed to every engine).

The built-in export path needs no code: woca speaks the OTLP protocol
natively, and the Langfuse plugin is enabled by configuration — the
`langfuse_*` settings keys (personal UI: settings → plugins) or the
`WOCA_LANGFUSE_HOST/PUBLIC_KEY/SECRET_KEY` environment variables — for
every form (CLI, serve, TUI, embedded). See the repository README's
observability section. Enterprise deployments configure it from the
console instead (individual users cannot).

## Resource lifecycle

**`defer eng.Close()`** after a successful `New`: it releases the plugin
manager, the agent, and the build-time teardown hooks, exactly once.
`Session.Close` only ends its conversation. The one-shot forms
(`Query`, `NewSession`) own their engine — closing the session releases
both, and a `Query` whose events have drained is already fully released.
Every Close here is safe to call twice.

The zero `Options` is the CLI's default posture with headless-safe interrupt
handling. Embedded runs pin the log level to `error` and discard log output so
the agent cannot spam the host process.

## Wire parity with stream-json

`Event.WireJSON()` serializes an event into the flattened stream-json shape
emitted by `woca -p --output-format stream-json` — same keys and values (key
order may differ), so one parser handles both the CLI subprocess output and
the in-process engine. This is the format `eval/woca_agent.py` consumes. One
caveat: `Message.Role` is normalized to `"assistant"` / `"user"` in engine
events, while CLI stream-json message lines carry the raw langchain-golang
values (`"ai"` / `"tool"`); only the result envelope is fully identical.

## Known limitations

(none currently — token usage for streaming runs is reported correctly since
langchain-golang v0.7.0, which yields a terminal usage-only chunk)

## Middleware

The engine runs the fork's agent-middleware vocabulary inside its own graph
nodes — woca is a custom loop, not `create_react_agent`, so the engine's
nodes are the executor. Middleware types come from
`langchain-golang/langchain/agents/middleware` (ModelRequest, ModelResponse,
Command) and the hook interfaces from `langchain-golang/langchain/agents`
(WrapModelCall/WrapToolCall); registering one is `WithMiddleware(mw...)`
(or `Config.Middlewares` / `agentbuild.Options.Middlewares`, or a plugin
implementing `MiddlewareProvider`).

Execution model:

- `WrapModelCall` wraps the model node's real call: the request carries the
  conversation with the assembled system prompt lifted into its field, the
  bound tools, and the live graph state; the innermost handler re-assembles
  and runs the existing streaming path. Registration order is execution
  order for the outermost wrap. `ModelResponse.Result` rewrites the reply;
  an `ExtendedModelResponse`'s `Command.Update` writes state (`messages`
  appends through the reducer; contributed keys ride their reducers;
  unknown keys ride langgraph's implicit LastValue).
- `WrapModelCall` Model and Tools rewrites take effect per call
  (`request.Override(middleware.WithModel(...))` /
  `WithTools(...)`): the innermost handler re-prepares the call from the
  request the chain produced — a swapped model is run through the same
  wrapper chain assembly applies (`Config.ModelWrappers` + the chat-span
  observation, so swapped calls still record spans and keep wrapper
  semantics) with the request's tools bound, and a changed tools list on
  the same model rebinds the tools on the bound stack. A request that
  still matches what was bound (same model, same tool entries) runs the
  bound model itself — no rebind. The request's `Model` must be a
  `language.ChatModel` and its `Tools` entries `core/tools.Tool` (the
  fork's checks). `ToolChoice` and `ResponseFormat` overrides remain
  unsupported — woca has no structured-output face; the fields ride the
  request for middleware visibility only.
- `WrapToolCall` wraps pure tool execution only — the permission chain
  (tool guards, PreToolUse hooks, approval) decides upstream whether the
  call runs at all. Middleware may rewrite args, substitute the result, or
  redirect the implementation (`ToolCallRequest.Override`). A wrapped
  result carries content only; execution metadata belongs to the real
  path middleware may have bypassed.
- `BeforeAgentHook` runs once per agent invocation, before the first
  model node, against the invocation's initial state (the assembled
  messages plus channels). Its returned update merges into the initial
  state the graph starts from: a `"messages"` key rides the seeding
  reducer (an injection appends to the conversation, it does not replace
  it) and custom keys ride their channels, so state injections survive
  into the run — visible to `WrapModelCall` in `request.State`. The
  hooks run in registration order; Invoke's internal retries
  (compaction, output-limit recovery) replay the recorded update instead
  of re-running them.
- `AfterAgentHook` (error-only) / `AfterAgentUpdateHook`
  (update-returning) run once after the invocation's terminal state —
  normal completion, an error result, or an interrupt-driven pause; a
  resumed run fires them again at its own ending. They are the cleanup
  slot (fork precedent: `ShellToolMiddleware` closing sessions), and the
  two hook shapes are deliberately asymmetric with `BeforeAgent`: woca
  rebuilds state per run, so an after update is NOT written back, and an
  after-hook error is logged (obs store, when wired), never fatal — the
  run already produced its result; a cleanup error must not bury it. A
  Before error, by contrast, fails the run cleanly before anything
  started. Resume never re-runs `BeforeAgent` — its injections are
  already in the checkpointed history (the once-flag rides the
  invocation, not the process). Background Task children are their own
  invocations (a fresh scope per child); the goal-mode execute cycles
  are fresh agent invocations, so the hooks fire per cycle.
- `StateSchemaContributor` fields register at graph build, before the
  woca-owned channels (a name conflict keeps the woca reducer).
  `ToolProvider` tools merge ahead of the caller's extra tools.
- The whole stack is inherited by subagents — interception does not stop
  at the Task boundary.

Fail-fast contract: `Command.Update` keys `jump_to` and
`structured_response` (create_agent-only semantics — woca has no jump
graph) and any `Command` carrying Goto/Resume/Graph fail the run with an
explicit error rather than being silently dropped; a `BeforeAgent` update
carrying either key fails the run the same way, before any model call.
With no middleware installed the loop is byte-identical to the
un-instrumented path.

`WrapModelStreamHook` (streaming): a middleware's
`TransformModelStream(next)` receives the inner transform and returns one
wrapping it; composition folds backward over the stack so the
first-registered middleware is outermost — identical ordering to
`WrapModelCall` nesting. The composed transform is applied per model call
to every streamed text delta before it is emitted (an empty result
suppresses the delta — the PII-redaction case) and to the assembled reply
text the call returns, so the final message stays consistent with the
streamed deltas; the raw accumulation never leaves the call. Reasoning
deltas and restart markers are not transformed (the hook is scoped to
text). When a `WrapModelCall` chain holds the stream, the transform still
runs inside the call and the chain rewrites on top of the transformed
reply.

Minimal embedder:

```go
type logger struct{}

func (logger) WrapModelCall(ctx context.Context, r middleware.ModelRequest,
	next middleware.ModelHandler) (middleware.ModelResponse, error) {
	start := time.Now()
	resp, err := next(ctx, r) // you ARE the model call: rewrite, cache, retry...
	log.Printf("model call: %d messages, err=%v, took %s", len(r.Messages), err, time.Since(start))
	return resp, err
}

eng, _ := engine.New(engine.WithMiddleware(logger{}))
```

### Prebuilt middleware from the langchain-golang shelf

Because the plane speaks the fork's vocabulary, the fork's own prebuilt
middleware mounts directly — `engine.WithMiddleware(mw)` with no adapter.
Verified by test (`engine/forkmiddleware_test.go`):

| Prebuilt | Mounts | Notes |
|---|---|---|
| `middleware.NewModelRetryMiddleware` | yes | transient-error retry around the model call |
| `middleware.NewToolRetryMiddleware` | yes | retry around tool calls |
| `middleware.NewModelFallbackMiddleware` | yes | model chain fallback; models resolve through the fork's chatmodels registry |
| `middleware.NewSummarizationMiddleware` | yes | its state fields ride StateSchemaContributor; woca's own compaction stays authoritative for history |
| `middleware.NewPIIMiddleware` / `NewPIIStreamTransformer` | yes | input/output scanning + stream redaction; contributes its fingerprint state field |
| `middleware.NewModelCallLimitMiddleware` | yes (run limit) | the thread-limit counter rides state that woca rebuilds per run, so on this plane a thread limit degrades to per-run; host-side cross-run counting belongs in a BeforeAgent hook |

Not mountable: the middleware whose semantics assume create_agent's
control flow — `HumanInTheLoopMiddleware` (interrupt-mode) and anything
routing through `jump_to` — fail fast on the woca plane by design. The
shell/todo/file-search families mount interface-wise but overlap woca's
own builtin tools (Bash, TodoWrite, Grep) — evaluate per embedding
rather than stacking both.
