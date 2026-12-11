# woca partners — official batteries

The `partners` module carries the official heavy batteries for the
[woca embedding engine](../engine): durable checkpoint storage and the
LadyM factual-memory engine. Each battery implements an interface the
engine already consumes — drop one in through the matching `engine`
option and the embedded default steps aside.

Import path:

```
go get github.com/projanvil/woca/partners@vX.Y.Z
```

The module tracks the engine's interfaces; it is versioned independently
(`partners/vX.Y.Z` tags) and requires the matching `woca/engine` release.

## What ships

| Package | Implements | Engine option |
|---|---|---|
| `partners/sqlite` | `lgcheckpoint.Saver` — durable SQLite graph checkpoints | `engine.WithCheckpointSaver(partners/sqlite.Saver(dir))` |
| `partners/postgres` | `lgcheckpoint.Saver` — durable Postgres graph checkpoints | `engine.WithCheckpointSaver(partners/postgres.Saver(ctx, dsn))` |
| `partners/ladym` | `memory.Engine` — embedded LadyM factual memory (local DB) | `engine.WithMemoryEngine(partners/ladym.Engine(cfg))` |
| `partners/ladym` (Remote) | `memory.Engine` — a LadyM deployment's memory API | `engine.WithMemoryEngine(partners/ladym.Remote(cfg))` |

Without a battery the engine runs its in-process defaults (a MemorySaver
for checkpoints, an in-memory store for facts) — fine for a single
process, gone at exit. The batteries are what make pauses, resumes, and
memory survive restarts and share across processes.

## Checkpoint savers

```go
import (
	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/sqlite"     // or partners/postgres
)

saver, err := sqlite.Saver(filepath.Join(dir, "checkpoints.db"))
if err != nil { panic(err) }

eng, err := engine.New(ctx,
	engine.WithModelSpec(engine.DefaultAnthropic),
	engine.WithAPIKey(key),
	engine.WithCheckpointSaver(saver), // pauses/resumes now survive restarts
)
```

- `sqlite.Saver(dir)` opens (creating if needed) the SQLite file
  `checkpoints.db` under `dir`.
- `postgres.Saver(ctx, dsn)` opens the Postgres schema at `dsn`
  (creating the tables if absent).

## LadyM memory

```go
import (
	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/ladym"
)

mem, err := ladym.Engine(ladym.EngineConfig{
	DefaultWorkspace: "acme",
})
if err != nil { panic(err) }

eng, err := engine.New(ctx,
	engine.WithModelSpec(engine.DefaultAnthropic),
	engine.WithAPIKey(key),
	engine.WithMemoryEngine(mem), // factual memory; Recall/Remember/Consolidate
)
```

- `ladym.Engine(cfg)` embeds a LadyM engine over a local database
  (`cfg.DBPath`; empty resolves to the default under the woca home).
  `cfg.Embedding` selects the vector backend (inherit | hashing | openai
  | ollama | http — LadyM's own vocabulary); `cfg.LLM` selects offline
  consolidation (inherit | none).
- `ladym.Remote(cfg)` points the same `memory.Engine` interface at a
  LadyM deployment (`cfg.Endpoint`, `cfg.Username`, `cfg.Password`) —
  the multi-tenant posture: memory state shared across processes,
  nothing embedded locally.
- `ladym.Export` / `ladym.Import` move memories between engines
  (workspaces, facts and episodes) as JSON streams.

## 中文说明 / Chinese overview

`partners` 模块承载 woca 嵌入引擎的官方重型电池：持久化检查点存储与
LadyM 事实记忆引擎。每块电池实现的都是引擎已经在消费的接口——通过对应的
`engine` 选项接入即可，嵌入式默认实现自动让位。

- **检查点存储**：`partners/sqlite`（`Saver(dir)`，SQLite 文件）与
  `partners/postgres`（`Saver(ctx, dsn)`，Postgres 表），实现 fork 的
  `lgcheckpoint.Saver`，经 `engine.WithCheckpointSaver` 注入。不装电池时
  引擎用进程内 MemorySaver——单进程够用，退出即逝；装上之后暂停/恢复
  （含跨重启的延迟中断应答）与多进程共享才真正落地。
- **LadyM 记忆**：`partners/ladym` 的 `Engine(cfg)`（本地库嵌入式）与
  `Remote(cfg)`（指向一个 LadyM 部署的多租户姿态）实现引擎的
  `memory.Engine` 接口，经 `engine.WithMemoryEngine` 注入；`Export`/
  `Import` 以 JSON 流在引擎之间搬运记忆。
- 模块独立版本化（`partners/vX.Y.Z` tag），要求与之匹配的
  `woca/engine` 发行版；上游应用同时 `go get` 两者即可。
