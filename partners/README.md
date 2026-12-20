# woca partners — official batteries

The `partners` module carries the official batteries for the
[woca embedding engine](../engine). A battery is one implementation of a
capability domain the engine defines an interface for — storage,
memory, perception, graph, sandbox — and it never comes from the engine
itself: the engine core stays dependency-free, a host pays for a
capability only when it imports the battery that provides it.

Import path:

```
go get github.com/projanvil/woca/partners@vX.Y.Z
```

The module tracks the engine's interfaces; it is versioned independently
(`partners/vX.Y.Z` tags) and requires the matching `woca/engine` release.

## Module layout and versioning

Each capability domain is its own Go module — independently required,
independently tagged:

```
partners/                # the all module: requires every domain (meta)
partners/storage/        # tag partners/storage/vX.Y.Z  (sqlite, postgres)
partners/memory/         # tag partners/memory/vX.Y.Z   (ladym)
partners/perception/     # tag partners/perception/vX.Y.Z (scv)
partners/sandbox/        # tag partners/sandbox/vX.Y.Z  (applecontainer)
```

- `go get github.com/projanvil/woca/partners/sandbox` pulls exactly one
  domain's dependency graph; nothing from the other domains enters your
  go.mod.
- Version relationships follow Go's minimum-version selection: a domain
  requires the oldest engine release its code needs; consumers requiring
  a newer engine transparently win. Engine releases that stay
  source-compatible require no domain release; a breaking engine change
  means a release only from the domains whose imports it touched.
- The all module's version tracks the capability set (a domain joining
  or leaving), not implementation releases — it stays comparatively
  stable. Its requires are filled in at release time, after the domain
  tags exist.
- Local development: the repository go.work lists every module; domain
  packages resolve through the workspace with no requires needed.

## The capability map

Batteries are organized by the domain they implement. Any number of
implementations may exist per domain; the engine's interface is the
contract, and swapping batteries is an assembly-time decision.

| Domain | Battery | Implements | Injection |
|---|---|---|---|
| checkpoint storage | `partners/storage/sqlite` | `lgcheckpoint.Saver` — durable SQLite graph checkpoints | `engine.WithCheckpointSaver(sqlite.Saver(dir))` |
| checkpoint storage | `partners/storage/postgres` | `lgcheckpoint.Saver` — durable Postgres graph checkpoints | `engine.WithCheckpointSaver(postgres.Saver(ctx, dsn))` |
| memory | `partners/memory/ladym` | `memory.Engine` — embedded LadyM factual memory (local DB) | `engine.WithMemoryEngine(ladym.Engine(cfg))` |
| memory | `partners/memory/ladym` (Remote) | `memory.Engine` — a LadyM deployment's memory API | `engine.WithMemoryEngine(ladym.Remote(cfg))` |
| perception | `partners/perception/scv` | host tools — SCV code analysis + structure-graph queries | `engine.WithTools(scv.Tools(store, client)...)` |
| graph | vectra (via `partners/perception/scv` `Graphs`) | read-only structure-graph queries over SCV snapshots | surfaced through the scv tools today; a standalone partner slots here if a second graph backend appears |
| sandbox | `partners/sandbox/applecontainer` | `executor.Executor` — per-run Linux micro-VMs through Apple's container CLI | run-scoped: `runexec.WithRunExecutor(ctx, applecontainer.New(cfg))`; the woca serve form wires it behind the `local-sandbox-enabled` setting |

Without a battery the engine runs its in-process defaults (a MemorySaver
for checkpoints, an in-memory store for facts, commands on the local
machine) — fine for a single process, gone at exit. The batteries are
what make pauses, resumes, memory and sandboxed execution survive
restarts and share across processes.

## Checkpoint savers

```go
import (
	"github.com/projanvil/woca/engine"
	"github.com/projanvil/woca/partners/storage/sqlite"     // or partners/postgres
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
	"github.com/projanvil/woca/partners/memory/ladym"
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
	"github.com/projanvil/woca/partners/perception/scv"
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

## Apple container sandbox

```go
import (
	"github.com/projanvil/woca/partners/sandbox/applecontainer"
	"github.com/projanvil/woca/engine/runexec"
)

if st := applecontainer.Probe(""); st.Supported {
	x, err := applecontainer.New(applecontainer.Config{HostRoot: workspace})
	if err != nil { panic(err) }
	defer x.Close()
	ctx = runexec.WithRunExecutor(ctx, x) // commands now run inside the VM
}
```

- `Probe(cli)` reports whether the host can run the sandbox: the platform
  gate (macOS on Apple Silicon) plus the container CLI lookup
  (`WOCA_CONTAINER_CLI` override, else PATH) and a version check (1.x is
  the tested surface). The verdict carries an actionable reason.
- `New(cfg)` provisions lazily: `container create` (workspace bind-mounted
  at `/workspace`, `--network none`, 4 GiB balloon, host uid/gid) then
  `start`; each command is an `exec` (~30 ms warm). `Close` kills and
  removes the container. Non-zero exits propagate as `ExitCode`, stdin
  pipes and background processes work.
- macOS binaries (Xcode, Homebrew) do not run inside — the guest is
  Linux userland; x86_64 payloads need `--rosetta`.
- The woca serve form wires this behind the `local-sandbox-enabled`
  setting (per-run provisioning, fail-closed when enabled but
  unsupported); embedded hosts inject it wherever `runexec` contexts are
  assembled.

## 中文说明 / Chinese overview

`partners` 模块承载 woca 嵌入引擎的官方重型电池：持久化检查点存储与
LadyM 事实记忆引擎。每块电池实现的都是引擎已经在消费的接口——通过对应的
`engine` 选项接入即可，嵌入式默认实现自动让位。

- **检查点存储**：`partners/storage/sqlite`（`Saver(dir)`，SQLite 文件）与
  `partners/storage/postgres`（`Saver(ctx, dsn)`，Postgres 表），实现 fork 的
  `lgcheckpoint.Saver`，经 `engine.WithCheckpointSaver` 注入。不装电池时
  引擎用进程内 MemorySaver——单进程够用，退出即逝；装上之后暂停/恢复
  （含跨重启的延迟中断应答）与多进程共享才真正落地。
- **LadyM 记忆**：`partners/memory/ladym` 的 `Engine(cfg)`（本地库嵌入式）与
  `Remote(cfg)`（指向一个 LadyM 部署的多租户姿态）实现引擎的
  `memory.Engine` 接口，经 `engine.WithMemoryEngine` 注入；`Export`/
  `Import` 以 JSON 流在引擎之间搬运记忆。LadyM v0.11.0 只做记忆：代码
  索引器从所有版本移除（`SearchCode` 返回空、`IndexCode` 返回说明），
  代码结构归 SCV；升级后 `gotreesitter` 出模块图（模块下载 −48 MB，
  partner 链接体积约 −30%）。
- **能力域层级**：电池按其实现的能力域组织——检查点存储（sqlite、
  postgres）、记忆（ladym）、感知（scv）、图关系（vectra，今天经 scv 的
  快照面暴露）、沙盒（applecontainer）。引擎只定接口不挑实现，换电池是
  装配时决定。
- **Apple container 沙盒**：`partners/sandbox/applecontainer` 实现引擎的
  `executor.Executor`——每 run 一台 Linux 微虚拟机（Apple container 框架
  CLI 驱动）：工作区 bind 到 /workspace、网络断开、文件面 jailed、
  Close 即销毁。`Probe` 报告宿主可用性（平台门 + CLI 查找 + 版本检查）；
  注入走 `runexec.WithRunExecutor`（woca serve 形态挂在
  local-sandbox-enabled 设置后面）。导入零新增依赖——驱动是外部 CLI
  子进程。
- **SCV 代码结构**：`partners/perception/scv` 的 `Remote(cfg)` 对接 `scv serve`
  HTTP 服务（提交分析 run、跟随作业、取消/恢复、模型配置），`Graphs(cfg)`
  只读查询 SCV 落盘的 `structure.vg` 快照（repos/符号搜索/节点/Cypher/
  影响面/摘要校验的源码提取），`Tools(store, client)` 把两半变成宿主工具
  声明经 `engine.WithTools` 注入（查询类 CatRead，`scv_run` 为 CatWrite）。
- 模块独立版本化（`partners/vX.Y.Z` tag），要求与之匹配的
  `woca/engine` 发行版；上游应用同时 `go get` 两者即可。
