# woca partners — official batteries

The `partners` module carries the official heavy batteries for the
[woca embedding engine](../engine): durable checkpoint storage, the
LadyM factual-memory engine, and the SCV code-structure partner. Each
battery implements an interface the engine already consumes — drop one
in through the matching `engine` option and the embedded default steps
aside.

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
| `partners/scv` | host tools — SCV code analysis + structure-graph queries | `engine.WithTools(scv.Tools(store, client)...)` |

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
- LadyM v0.11.0 does memory only: the code indexer is gone from every
  edition, so this battery's `SearchCode` answers empty and `IndexCode`
  reports the same — code structure moved to SCV (below). Upgrading
  drops `gotreesitter` from the module graph (−48 MB module download;
  the linked partner test binary shrank ~30%).

## SCV code structure

```go
import (
	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/scv"
)

client, err := scv.Remote(scv.RemoteConfig{
	Endpoint: "http://127.0.0.1:7788", // a `scv serve` deployment
})
store, err := scv.Graphs(scv.GraphConfig{}) // reads ~/.scv snapshots
decls, err := scv.Tools(store, client)

eng, err := engine.New(ctx, ...,
	engine.WithTools(append([]engine.ToolDecl{engine.UseBuiltin()}, decls...)...),
)
```

- `scv.Remote(cfg)` is the client for the SCV HTTP service (`scv serve`,
  REST + SSE under `/api/v1`): start analysis runs (`Run`), follow jobs
  (`Job`, `Progress`, `Events`, `Wait`), cancel and resume them, and
  read or set the service's model configuration.
- `scv.Graphs(cfg)` is the read-only query surface over the
  `structure.vg` snapshots those runs leave under the SCV home (and
  every directory in the `analysis-dirs.json` registry): repos, symbol
  search, node lookup, Cypher, and blast-radius impact, with
  digest-verified source extraction. It links
  `github.com/projanvil/vectra` (pure Go, no cgo) and reads the same
  files SCV's own CLI and graph MCP read — no second source of truth.
- `scv.Tools(store, client)` turns both halves into host-tool
  declarations: read-only graph queries (`scv_repos`, `scv_search`,
  `scv_node`, `scv_cypher`, `scv_impact`, `scv_job`) plus
  `scv_run` (CatWrite — an analysis writes artifacts on the SCV host).
  Either half may be nil.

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
  `Import` 以 JSON 流在引擎之间搬运记忆。LadyM v0.11.0 只做记忆：代码
  索引器从所有版本移除（`SearchCode` 返回空、`IndexCode` 返回说明），
  代码结构归 SCV；升级后 `gotreesitter` 出模块图（模块下载 −48 MB，
  partner 链接体积约 −30%）。
- **SCV 代码结构**：`partners/scv` 的 `Remote(cfg)` 对接 `scv serve`
  HTTP 服务（提交分析 run、跟随作业、取消/恢复、模型配置），`Graphs(cfg)`
  只读查询 SCV 落盘的 `structure.vg` 快照（repos/符号搜索/节点/Cypher/
  影响面/摘要校验的源码提取），`Tools(store, client)` 把两半变成宿主工具
  声明经 `engine.WithTools` 注入（查询类 CatRead，`scv_run` 为 CatWrite）。
- 模块独立版本化（`partners/vX.Y.Z` tag），要求与之匹配的
  `woca/engine` 发行版；上游应用同时 `go get` 两者即可。
