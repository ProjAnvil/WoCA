# 持久化定时任务（durable scheduled tasks）— Design Spec

日期:2026-12-06 · 状态:draft → audited in place · 基线:main @ 1a9446d1（分支 feature/scheduled-tasks,含 langchain v0.15.0 + aoa v0.3.0 依赖升级）
来源:用户令——用 aoa v0.3.0（pkg/ 已开放宿主嵌入）做 always-on 定时任务能力;首页左侧「定时任务」入口,形态对齐其他 harness agent 面;其他 agent 可读写任务。前后端 + 单测 + 覆盖率 + e2e;英文 commit/代码/assertion;i18n。

## 0. 总览与非目标

**做什么**:跨重启持久的定时任务。任务绑定一个会话,按 cron 表达式(5 字段,复用 `internal/agent/cron.go` 的 `cronMatcher`)或一次性 `due_at` 触发;触发 = 以 `trigger:"scheduled-task"` 的 auto run 唤醒目标会话(与 wake driver 同一条 `startRunWith` 路径);dispatch 模式自动入队。全局管理面:REST `/api/scheduled` + web 侧栏面板(创建/编辑/删除/启停)。

**存储位置裁定(用户疑虑「EE 版放 remote」→ 成立)**:
- 个人版(`woca serve`/`woca web`/bridge):**本地 woca.db**(`~/.woca/woca.db`)。承载 = **aoa v0.3.0 `pkg/store`** 经 `store.FromDB(settings.DB().DB)` 落 `timers` 表——个人版即 aoa 的目标部署形态(单进程、sqlite),这是「import aoa」的实际落点。
- EE(dispatch 网关/多副本、pg):**远端共享 wocadb**(pg,RLS 租户隔离)新增 `scheduled_tasks` 表。aoa `pkg/store` 是 sqlite-only,不覆盖 pg;EE 的任务必须让所有网关副本与 worker 可见,只能在服务端共享库里。edge/bridge 不存任务(任务在 agent 活着的地方)。
- 形态分叉只在装配缝:`internal/scheduled.Backend` 接口,两个实现(assembly 时注入),核心路径零形态嗅探。

**非目标**:
- TUI 的持久任务(TUI 无 server;`ScheduleCron` 会话内存提醒原样保留,后续统一另立)。
- aoa inbox/outbox/approvals 控制面的采纳(woca 已有 wake/queue/HITL;本轮只取 timers 表 + 语义)。
- 既有 in-memory cronScheduler 与活动面 crons tab 的迁移/合并(概念上 = 会话提醒,与持久任务并存)。
- 通知外送渠道(outbox→IM/email)、Quiet 时段、任务历史审计流。
- dispatch 模式下活动面 501 的既有限制照旧(全局任务 API 不依赖活动面)。

## 1. 现状核证(file:line @ 基线)

- 既有调度唯一面:`internal/agent/cron.go:17-22` 会话内内存态,「Entries die with the session (nothing is persisted)」;20s ticker;触发走 `a.QueueNotificationFor` → mid-turn 队列(`<scheduled-task>` 通知)。
- 唤醒路径:`internal/server/wake.go:63-153` `wakeLocked` → `s.startRunWith(s.wakeCtx(sid), sid, CoalesceQueuedInputs(items), workspace, nil, runOptions{auto:true, trigger:tag})`;`internal/server/runs.go:526-535` **dispatch 模式同一调用自动转 `enqueueRun`**——持久任务触发直接复用,零 dispatch 新代码。
- 租户恢复:`wakeCtx`(wake.go:166-180)从 ledger `SessionTenant` 恢复租户,定时触发无请求上下文,直接可用。
- 存储基建:`internal/wocadb/db.go:209-532` 双方言 migrate() + `WithMigrateLock`(615-640)+ pg RLS(309-347)+ 访问器模式(sessionstate.go);`wocadb.DB` 内嵌 `*sql.DB`(db.go:35-39)→ aoa `store.FromDB` 可挂。runstate 的原子认领惯用法:`internal/runstate/runstate.go:230-246`(pg `UPDATE…RETURNING`)/277-305(sqlite 事务内 select-then-update)。
- 后台循环缝:`Server.ServeStarted` 已有 lease reconcile ticker(`internal/server/server.go:574-589`)——触发循环放同处。
- 工具注册:`internal/agent/agent.go:632-656` 工具组装,`cfg.ExtraTools`(647)注入位;子代理 deny-list 在 634(现含 `"ScheduleCron"`)。
- REST 惯例:`internal/server/server.go:440-526` 单 mux + `s.route(mux, method path, scope, handler)`;响应用 `httpx.WriteJSON`/`{"error"}`(internal/platform/httpx)。
- aoa v0.3.0 `pkg/store`:`Timer{ID,SessionID,Kind,Name,DueAt,IntervalSec,Payload,Status,CreatedAt,LastFiredAt}`;`AddTimer/ListTimers(sessionID)/GetTimer/CancelTimer/UpdateTimer/DueTimers/MarkTimerFired`;`FromDB(db)` 宿主共享 sqlite 文件。无认领/租约(单循环假设)——个人版单进程成立。
- 前端:无 router,Pinia store + overlay panel(`WocaApp.vue:125-155`);侧栏 footer 条目模式(`Sidebar.vue:296-310`);参考页 SettingsPanel/ActivityPanel;确认框 `stores/confirm.ts`;i18n 双语包 + 递归键位奇偶测试(`web/src/i18n/locales.test.ts:32-41`);vitest colocated;e2e 自动发现(`e2e/tests/personal/*.spec.ts`),专用实例 + scripted model 模式(`e2e/fixtures/dedicated.ts`、`scriptedModel.ts`)。

## 2. 设计

### D1 任务模型与 `internal/scheduled` 服务

```go
type Task struct {
    ID          string
    SessionID   string    // 目标会话(触发时唤醒它)
    Name        string
    Prompt      string    // 触发时作为 Human 输入送达
    Spec        string    // cron 5 字段;或 "@once" + DueAt 一次性
    DueAt       time.Time // 一次性触发时刻(Spec=="@once" 时有效)
    NextFireAt  time.Time // 服务端按 cronMatcher 维护
    LastFiredAt time.Time
    Enabled     bool      // 停用=暂停触发,不删行
    CreatedAt   time.Time
}

type Backend interface { // 装配缝:个人=aoa,EE=wocadb
    Create(ctx, Task) (Task, error)
    List(ctx) ([]Task, error)
    Get(ctx, id) (Task, error)
    Update(ctx, Task) error            // 全量字段替换
    Delete(ctx, id) error
    ClaimDue(ctx, now, limit) ([]Task, error) // 原子:仅返回并占用到期行
    Complete(ctx, id, next time.Time, fired time.Time, ok bool) error
}
```

- cron 头脑只在服务层:`parseCron`/`matcher.next` 从 `internal/agent/cron.go` 提到 `internal/scheduled`(纯函数,两处共用;agent 包 re-export 保持兼容)。`@once` 任务 `Complete` 后置 `Enabled=false`(保留行供页面看历史);cron 任务 `Complete` 时写入 `next = matcher.next(fired)`。
- `Fire` 回调注入:`Service.FireDue(ctx, now) int` 对每个 ClaimDue 行调 `fire(task)`(server 注入 = `startRunWith(wakeCtx(task.SessionID), …, messages.Human(task.Prompt), workspaceOf, nil, runOptions{auto:true, trigger:"scheduled-task"})`);失败(会话已删/活动 run 冲突)不阻塞:ok=false 时 cron 任务顺延一个周期(`next = matcher.next(now)`),`@once` 置停用;连续失败不重试风暴(每周期至多一次尝试)。会话不存在 → 直接停用该任务(页面可见)。
- 循环:server `ServeStarted` 起 30s ticker(对齐既有 cron 粒度);多副本安全由 ClaimDue 原子性保证(EE)。个人版 aoa 后端的 ClaimDue = `DueTimers` + `MarkTimerFired`(幂等,单进程无竞争)。

### D2 两个 Backend 实现

- **aoa(个人/bridge,sqlite)**:`FromDB(settings.DB().DB)`——aoa schema(inbox/timers/outbox/approvals/dedup/leases)落在 woca.db,本轮只用 `timers`。映射:`Spec`/`Enabled`/`NextFireAt` 编码进 aoa `Timer`:`Kind=follow-up`、`DueAt=NextFireAt`、`Payload=JSON{prompt,spec,due_at,enabled}`、`Name`、`SessionID`、`IntervalSec=0`(周期由服务层 re-arm,不用 aoa periodic——语义归一头)。`Status` cancelled↔`Enabled=false`+完成态。woca.db 无 aoa 表时 FromDB 自动建表(CREATE IF NOT EXISTS),老库零迁移。
- **wocadb(EE,pg/sqlite)**:`scheduled_tasks` 表加入 migrate() 双方言列表(pg 带 tenant_id/RLS policy,套 session_state 模板)。列:id/session_id/name/prompt/spec/due_at/next_fire_at/last_fired_at/enabled/created_at(+pg tenant_id、lease_owner/lease_until 供 ClaimDue 原子占用)。ClaimDue:pg `UPDATE…WHERE next_fire_at<=now AND enabled AND (lease_until<now OR lease_owner='') RETURNING` 惯用法;sqlite 事务内 select-then-update(照抄 runstate.claimSQLite)。访问器文件 `internal/wocadb/scheduledtask.go`(`switch d.Dialect` 占位符 `$N`/`?`,`beginTenant` SET LOCAL)。
- 后台循环只在 serve 进程跑(personal serve/bridge 进程、EE dispatch 网关进程);worker/woca-scheduler 不跑循环(只消费 runs 队列)——与 aoa embedding 指南「loops once per deployment」一致,但多网关副本可共存(ClaimDue 原子)。

### D3 REST API(`/api/scheduled`,always-mounted,不随 ActivityAPI 501)

- `GET /api/scheduled` → `{"tasks":[…]}`(全量,租户内)
- `POST /api/scheduled` `{session_id, name, prompt, spec?, due_at?}` → 201 `{"task":…}`(校验:session 存在、cron spec 可解析、prompt 非空)
- `PATCH /api/scheduled/{id}` `{name?, prompt?, spec?, due_at?, enabled?}` → `{"task":…}`(spec/due_at 变更重算 NextFireAt)
- `DELETE /api/scheduled/{id}` → 204
- scope:复用 authz 既有 scope 组(实现时按 `ScopeRunsWrite` 同级新设 `ScopeScheduledWrite` 或挂靠 sessions 域,以 gateway scope 表为准,倾向新增独立 scope)。
- 变更信号:复用 `activity_changed` 全局 SSE?不——新增 `scheduled_changed` 信号帧太重;页面自行轮询/操作后刷新(v1),SSE 契约脚本(`ci/check-sse-contract.sh`)不动。

### D4 Agent 工具(其他 agent 读写)

`ScheduledTask` 工具(名称与既有 `ScheduleCron` 区分;description 明确「durable, survives restarts, visible in the Scheduled Tasks panel」),actions: `create/list/update/delete/toggle`,参数对齐 REST。注入位:`servefront` 装配时构造 service 后经 `cfg.ExtraTools` 闭包注入(仅 server 形态;TUI 保持 `ScheduleCron`)。子代理 deny-list 增 `"ScheduledTask"`(与 `"ScheduleCron"` 同列——临时子代理不应跨会话改全局任务;teammate 走主 agent 工具面)。

### D5 前端(web)

- 侧栏 footer 新条目(lucide `CalendarClock`)+ tablet rail 按钮,键 `sidebar.scheduled`;`ScheduledPanel.vue` overlay(panel-pop 过渡),结构参考 ActivityPanel 的 data-state 机(loading/ready/error/empty)+ SettingsPanel 的分区。
- 列:名称、目标会话、spec(`@once` 显示时刻)、下次/上次触发、启停 switch、编辑/删除(confirm.ask danger)。创建/编辑对话框:会话选择器(现有会话列表)、name、prompt、spec(cron)或一次性日期时间。空态/骨架(WSkeleton)/行内 `role="alert"` 错误。
- 新文件:`api/scheduled.ts`(request/postJSON + `t('api.*Failed')` 标签)、`stores/scheduled.ts`(loaded/loading/error/items + load/create/update/remove,照 sections.ts 模式)、`components/ScheduledPanel.vue`、`components/scheduled/TaskEditDialog.vue`;`api/client.ts` 导出;i18n 新命名空间 `scheduled`(en+zh-CN 双包 + locales/index.ts 注册);`WocaApp.vue` 挂 panel;`Sidebar.vue` footer+rail 条目。
- 类型:`types.ts` 增 `ScheduledTask`。

### D6 测试与门禁

- Go 单测:`internal/scheduled`(服务:re-arm/失败顺延/会话删除停用/claim 并发——两后端各一套,aoa 后端用 `store.Open(t.TempDir())` 真 sqlite)、`internal/wocadb`(表迁移 + 访问器 + pg 方言 SQL 用例,照既有 wocadb 测试形态)、`internal/server`(API handlers + 循环 ticker 驱动 + 工具注入)、servefront 装配(两形态各起 service)。覆盖率:触及包 `go test -cover` 对齐仓库水位(≥90%,以 Makefile/CONTRIBUTING 现行门禁为准)。
- vitest:`stores/scheduled.test.ts`、`components/ScheduledPanel.test.ts`(vi.hoisted mock api/client、fresh pinia)、`Sidebar.test.ts` 增条目断言、`i18n/locales.test.ts` 自动覆盖双包奇偶。
- Playwright:`e2e/tests/personal/scheduled.spec.ts`——专用实例(dedicated.ts),scripted model;用例:①API 建任务(cron 每分钟)→面板可见 zh 文案;②`@once` due_at=+6s → 等待会话收到 scheduled-task run(scripted model 回复)→ 转写可见;③编辑 spec → NextFireAt 变化;④删除 → 消失;⑤i18n(en locale 切换后文案)。`e2e/regression/stages/08-personal-api.sh` 增 ph_* 段:CRUD + fire 黑盒。
- 门禁:英文 commit/代码/注释/assertion(仓库既有 english-only 扫描);`make web` 后跑 e2e(embed 陈旧坑);check-tokens。

## 3. 裁定记录

- **R1(修订于 B2 后)统一 wocadb 后端,aoa 降为设计参照**。初稿拟「个人版=aoa pkg/store timers、EE=wocadb scheduled_tasks」双后端。落码前核对 aoa v0.3.0 timer 管理 API 的生命周期约束,硬冲突三条:①`fired`/`cancelled` 均为终态且无 re-enable(`UpdateTimer` 保留 status,`CancelTimer` 不可逆)——woca 产品面需要「停用/启用」开关;②`last_fired_at` 只能经 `MarkTimerFired` 写入,而 follow-up 定时器一旦 fired 即终态,cron re-arm 必须另起行,行 ID 稳定性要靠 payload 对账兜底;③sqlite-only,EE pg 无位置。为个人版单造一层行对账兜底违反「修在语义归属层」。故两形态统一 `scheduled_tasks`(B2 已含双方言+RLS+claim);aoa 的贡献=v0.3.0 的 timers 表设计、claim/fence 语义与 embedding 指南(「loops once per deployment」)。aoa require 随 tidy 移出 go.mod;langchain v0.15.0 对齐保留。日后 aoa 若补齐 re-arm/enable 语义,可在 `scheduled.Backend` 接口后挂适配器。
- **R1′ EE 位置(用户疑虑核证成立)**:EE 任务在服务端共享 wocadb(pg,RLS runs 式处理——operator 可见全租户 due 行),触发循环在 dispatch 网关 serve 进程;不在 edge/bridge/worker 本地。个人版本地 `~/.woca/woca.db`。
- **R2 触发复用 wake 路径而非 aoa worker**:定时任务跑的是 woca harness run(会话上下文/技能/HITL 全量),不是 aoa 内置 CreateReactAgent;aoa 的 worker/inbox/outbox 不采纳。
- **R3 cron 头脑单点在服务层**,后端只存 `next_fire_at`+`enabled`;一次性 `@once` fire 后置 `Enabled=false` 保留行。
- **R4 旧 ScheduleCron 原样保留**(会话内存提醒);面板只展示持久任务。统一留待后续拍板。
- **R5 `@once` 支持进 v1**:产品上一次性提醒是高频诉求,e2e 也要靠它做确定性触发验证。
