# 持久化定时任务 — Plan(基线 feature/scheduled-tasks @ 5dc49c37)

Spec:docs/superpowers/specs/2026-12-06-scheduled-tasks-design.md。每步全绿(commit)再进下一步。

## B1 提取 cron 纯函数
- `internal/agent/cron.go`:`parseCron`/`cronMatcher`/`cronNextHorizon` 移至新包 `internal/scheduled/cron.go`(不改逻辑);`internal/agent` re-export(`parseCron = scheduled.ParseCron` 别名,`cron_test.go` 既有断言不动)。
- `go test ./internal/agent/ ./internal/scheduled/`。

## B2 wocadb scheduled_tasks 表 + 访问器
- `internal/wocadb/db.go`:pg 分支(213-302 附近)与 sqlite 分支(429-516 附近)migrate() 各加 `scheduled_tasks`(pg 含 tenant_id + RLS policy + lease 列;sqlite 无 tenant)。
- `internal/wocadb/scheduledtask.go`:Create/List/Get/Update/Delete/ClaimDue/Complete,`switch d.Dialect` 占位符,pg 走 `beginTenant`;ClaimDue pg 用 `UPDATE…RETURNING`、sqlite 事务 select-then-update(模板 runstate.go:230-305)。
- 测试 `scheduledtask_test.go`:sqlite 真库全操作 + ClaimDue 并发(两 goroutine 各 claim,无重叠);pg 方言 SQL 形状断言(照既有 wocadb pg 测试的跳过/形状模式)。

## B3 internal/scheduled 服务 + aoa 后端
- `scheduled.go`:Task/Backend/Service(Add/List/Get/Update/Delete/Toggle/FireDue;re-arm;失败顺延;会话缺失停用);`Fire func(ctx, Task) error` 注入。
- `aoabackend.go`:aoa `pkg/store` 映射(Payload=JSON 编码 spec/enabled/due_at/prompt);`NewAoaBackend(st *store.Store)`。
- 测试:两后端共用服务级用例表(接口驱动);aoa 后端 `store.Open(t.TempDir())`;并发 ClaimDue;ticker 驱动 FireDue。

## B4 server 接线:循环 + REST + 工具
- `internal/server/`:Server 增 `scheduled *scheduled.Service`(nil-gated);`ServeStarted` 起 30s ticker → `FireDue`;fire 回调 = `startRunWith(wakeCtx(session), …, trigger:"scheduled-task")`(照 wake.go:128)。
- 路由:GET/POST/PATCH/DELETE `/api/scheduled`(handler 文件 `scheduledapi.go`,scope 按网关 scope 表新增 `scheduled`)。
- `ScheduledTask` 工具:servefront 装配(service 就绪后)`cfg.ExtraTools` 注入;`internal/agent/agent.go:634` deny-list 增 `"ScheduledTask"`;`internal/tools/registry.go` 类别表增条。
- servefront:personal/bridge(有 settings.DB())→ aoa 后端;dispatch 网关(WOCA_RUN_DISPATCH=queue)→ wocadb 后端;装配点 `serve.go` agent build 附近。TUI/cmd 不接。
- 测试:handlers CRUD + 校验失败;ticker 驱动触发(dispatch 断言走 enqueueRun);工具 create/list/update/delete;nil-gated 形态(无 service 时 501/工具缺席)。

## B5 前端
- `types.ts` 增 ScheduledTask;`api/scheduled.ts` + client 导出;`stores/scheduled.ts`;`components/ScheduledPanel.vue` + `scheduled/TaskEditDialog.vue`;Sidebar footer+rail 条目;WocaApp 挂载;i18n `scheduled` 命名空间 en+zh-CN + index 注册;`api.ts` 错误标签键。
- vitest:store/panel/sidebar/i18n 奇偶(自动)。
- `make web`(embed)后手测一次 personal serve。

## B6 e2e + 回归
- `e2e/tests/personal/scheduled.spec.ts`(dedicated + scriptedModel;五用例见 spec D6)。
- `e2e/regression/stages/08-personal-api.sh` 增 scheduled CRUD + fire 段(ph_*)。
- `make e2e-personal ARGS=scheduled.spec.ts`;全量 `make e2e` 若时间允许。

## B7 门禁与提交
- `go test ./... -cover` 触及包水位;`gofmt`/`go vet`;web `check:tokens`、`test`;english-only 扫描(zh-CN 语言包除外)。
- 提交序列(英文):B1 `refactor(agent): extract cron parsing into internal/scheduled`;B2 `feat(wocadb): scheduled_tasks table with claim semantics`;B3 `feat(scheduled): durable task service with aoa and wocadb backends`;B4 `feat(server): scheduled-task loop, REST API, and agent tool`;B5 `feat(web): scheduled-tasks panel with i18n`;B6 `test(e2e): scheduled-tasks coverage`。
